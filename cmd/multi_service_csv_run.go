package main

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/LeanerCloud/cloud-commitments-go/pkg/provider"
	"github.com/LeanerCloud/cloud-commitments-go/pkg/reporter"
	"github.com/LeanerCloud/cloud-commitments-go/pkg/scorer"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/google/uuid"
)

// runCSVPathOrFatal runs the CSV purchase path and exits fatally on error.
// It isolates the error-to-fatal glue from runToolMultiService so that path
// stays under the cyclomatic-complexity budget while runToolFromCSV remains
// unit-testable via its returned error.
func runCSVPathOrFatal(ctx context.Context, cfg Config) {
	if err := runToolFromCSV(ctx, cfg); err != nil {
		log.Fatalf("%v", err)
	}
}

// prepareCSVPurchaseRun validates and loads everything runToolFromCSV needs
// before the per-service purchase loop: the audit log writability, the CSV
// file, filtering/sizing, the AWS config and caller account, the recommendation
// table, and the single run-wide purchase confirmation. Extracted to keep runToolFromCSV under the project's gocyclo
// budget.
//
// The audit-log check runs first and before any cloud API call, matching the
// non-CSV path (CheckAuditLogWritable in runToolMultiService). Before #1609
// this check ran only on the non-CSV path, so a CSV-mode purchase run could
// reach real purchase calls with no way to have written a durable,
// per-recommendation audit record even in principle.
//
// The confirmation runs once against the full post-filter set, as the
// non-CSV path does (confirmPurchaseRun, shared with runPurchaseAndReport).
// Before #1610 it was asked once per (service, region) with only that
// region's totals, and declining canceled only that region.
//
// A nil recs with a nil error means there is nothing to do (already logged):
// filtering left no recommendations, or the user declined the confirmation.
func prepareCSVPurchaseRun(ctx context.Context, cfg Config, csvModeCoverage float64, isDryRun bool) (recs []common.Recommendation, awsCfg aws.Config, outCfg Config, runID string, err error) {
	if err = CheckAuditLogWritable(cfg.AuditLog); err != nil {
		return nil, aws.Config{}, cfg, "", fmt.Errorf("cannot write audit log: %w", err)
	}

	AppLogger.Printf("📄 Reading recommendations from CSV: %s\n", cfg.CSVInput)
	recs, err = loadCSVRecommendations(cfg.CSVInput, csvThresholdNeedsFor(cfg))
	if err != nil {
		return nil, aws.Config{}, cfg, "", fmt.Errorf("failed to read CSV file: %w", err)
	}
	AppLogger.Printf("✅ Loaded %d recommendations from CSV\n", len(recs))

	err = rejectDuplicateSavingsPlanRows(recs)
	if err != nil {
		return nil, aws.Config{}, cfg, "", err
	}

	recs, preSizing, err := filterAndAdjustRecommendationsWithEvidence(ctx, recs, csvModeCoverage, cfg)
	if err != nil {
		return nil, aws.Config{}, cfg, "", err
	}
	if len(recs) == 0 {
		AppLogger.Println("⚠️  No recommendations to process after filtering")
		return nil, aws.Config{}, cfg, "", nil
	}

	return authorizeAndConfirmCSVRun(ctx, recs, preSizing, isDryRun, cfg)
}

func authorizeAndConfirmCSVRun(ctx context.Context, recs []common.Recommendation, preSizing map[string]int, isDryRun bool, cfg Config) (confirmed []common.Recommendation, awsCfg aws.Config, outCfg Config, runID string, err error) {
	awsCfg, err = loadAWSConfig(ctx, cfg)
	if err != nil {
		return nil, aws.Config{}, cfg, "", fmt.Errorf("failed to load AWS config: %w", err)
	}
	// The paying account is shown in the prompt, so resolve it first.
	cfg, err = withCallerAccount(ctx, awsCfg, cfg)
	if err != nil {
		return nil, aws.Config{}, cfg, "", err
	}
	fmt.Print(reporter.RenderTable(scorer.ScoredResult{Passed: recs}))
	if gateErr := confirmOverRecommendedGate(recs, preSizing, isDryRun, cfg); gateErr != nil {
		return nil, aws.Config{}, cfg, "", gateErr
	}
	if !confirmPurchaseRun(recs, isDryRun, cfg.CallerAccountID) {
		AppLogger.Printf("\n❌ Purchase canceled.\n")
		return nil, aws.Config{}, cfg, "", nil
	}

	return recs, awsCfg, cfg, uuid.New().String(), nil
}

// runToolFromCSV processes recommendations from a CSV input file.
// It returns an error instead of exiting so the orchestration glue is
// unit-testable; the caller (runCSVPathOrFatal) turns errors fatal.
func runToolFromCSV(ctx context.Context, cfg Config) error {
	isDryRun := effectiveDryRun(cfg)
	printRunMode(isDryRun)

	// Register SIGINT handler so an in-flight purchase run can be stopped
	// cleanly between regions, matching the non-CSV path
	// (runToolMultiService). Before #1610 this path had no SIGINT handling
	// at all: runToolMultiService registers it only on the non-CSV branch,
	// in code unreachable from CSV mode (the CSV branch returns first).
	defer registerShutdownSignalHandler(ctx)()

	csvModeCoverage := determineCSVCoverage(cfg)

	recs, awsCfg, cfg, runID, err := prepareCSVPurchaseRun(ctx, cfg, csvModeCoverage, isDryRun)
	if err != nil {
		return err
	}
	if len(recs) == 0 {
		return nil
	}

	return runCSVPurchases(ctx, awsCfg, recs, isDryRun, cfg, runID)
}

// runCSVPurchases groups the confirmed CSV rows by service and region, buys
// them, and writes the report and summary for whatever ran. A non-nil error
// is errAuditTrailLost, an unknown purchase outcome and/or errPurchasesFailed.
func runCSVPurchases(ctx context.Context, awsCfg aws.Config, recs []common.Recommendation, isDryRun bool, cfg Config, runID string) error {
	// Purchase IDs label the sizing via cfg.Coverage (effectiveSizingPct);
	// pin it to the coverage the CSV sizing used so the label cannot drift (#2248).
	cfg.Coverage = determineCSVCoverage(cfg)

	// Create account alias cache for lookup
	accountCache := NewAccountAliasCache(awsCfg)

	// Populate account names from account IDs
	populateAccountNames(ctx, recs, accountCache)

	// Group recommendations by service and region
	recsByServiceRegion := groupRecommendationsByServiceRegion(recs)

	// Process purchases
	allResults := make([]common.PurchaseResult, 0)
	var serviceResults []common.PurchaseResult
	serviceStats := make(map[common.ServiceType]ServiceProcessingStats)
	// allAdjustedRecs accumulates post-dedup recommendations so the final summary
	// reflects what was actually processed rather than the pre-dedup input slice.
	allAdjustedRecs := make([]common.Recommendation, 0)
	var auditErr error // errAuditTrailLost or an unknown purchase outcome: set by a region, stops the service loop too

	for service, regionRecs := range recsByServiceRegion {
		if stopRequested(ctx) {
			log.Printf("Shutdown requested; stopping before %s", getServiceDisplayName(service))
			break
		}

		AppLogger.Printf("\n━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━\n")
		AppLogger.Printf("🎯 Processing %s\n", getServiceDisplayName(service))
		AppLogger.Printf("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━\n")

		var serviceRecs []common.Recommendation
		serviceRecs, serviceResults, auditErr = processCSVService(ctx, awsCfg, service, regionRecs, isDryRun, cfg, runID)
		allAdjustedRecs = append(allAdjustedRecs, serviceRecs...)

		// Add service results to overall results
		allResults = append(allResults, serviceResults...)

		// Calculate service statistics (using only this service's results)
		stats := calculateServiceStats(service, serviceRecs, serviceResults)
		serviceStats[service] = stats
		printServiceSummary(service, stats)
		if auditErr != nil {
			break
		}
	}

	// Generate CSV filename and write report
	finalCSVOutput := generateCSVFilename(isDryRun, cfg)

	// Write CSV report
	writeCSVReport(allResults, finalCSVOutput)

	// Print final summary using the post-dedup slice so counts match what was
	// actually processed, not the pre-dedup input passed into the outer loop.
	printMultiServiceSummary(allAdjustedRecs, allResults, serviceStats, isDryRun)
	if stopRequested(ctx) {
		printInterruptedSummary(len(allResults), len(recs), allResults, isDryRun)
	}
	if auditErr != nil {
		AppLogger.Print(stopMessage(len(allResults), len(recs), allResults, auditErr))
	}
	return errors.Join(auditErr, purchaseFailureError(allResults, isDryRun))
}

// processCSVRegionPurchases handles a single (service, region) pair within
// the --input-csv purchase loop: builds the regional service client, runs
// the duplicate check, applies the --min-count floor to whatever the
// deduction left, and executes the purchase loop. ok=false means there is
// nothing to add for this region (an interrupt, a dry run that cannot
// target the region, or no service client yet) and the caller should move on.
// On a real run a region that cannot be bought (blank region, failed
// duplicate check) returns ok=true with its rows as failed, audited results.
// Extracted out of runToolFromCSV to keep it under the project's gocyclo
// budget.
func processCSVRegionPurchases(ctx context.Context, awsCfg aws.Config, service common.ServiceType, region string, recs []common.Recommendation, isDryRun bool, cfg Config, runID string) (processedRecs []common.Recommendation, results []common.PurchaseResult, ok bool, auditErr error) {
	clientRegion, err := clientRegionFor(service, region)
	if err != nil {
		AppLogger.Printf("  ❌ Cannot purchase %d %s recommendation(s) from the CSV: %v\n", len(recs), getServiceDisplayName(service), err)
		if isDryRun {
			return nil, nil, false, nil
		}
		results, auditErr = refuseRegionRows(recs, err, runID, cfg)
		return recs, results, true, auditErr
	}
	regionalCfg := awsCfg.Copy()
	regionalCfg.Region = clientRegion
	serviceClient := createServiceClient(service, regionalCfg)

	// Unreachable for services the loader accepts; kept as a guard.
	if serviceClient == nil {
		AppLogger.Printf("  ⚠️  Service client not yet implemented for %s\n", getServiceDisplayName(service))
		AppLogger.Printf("     (Skipping purchase phase for this service)\n")
		return nil, nil, false, nil
	}

	// Check for duplicate RIs to avoid double purchasing.
	adjustedRecs, dedupOK, checkErr := checkDuplicatesForCSVRegion(ctx, recs, serviceClient, service, region, isDryRun)
	if !dedupOK {
		if checkErr == nil {
			return nil, nil, false, nil
		}
		// Refused rows become failed, audited results so the report names
		// them and the run exits non-zero (see purchaseFailureError).
		results, auditErr = refuseRegionRows(recs, fmt.Errorf("duplicate check failed: %w", checkErr), runID, cfg)
		return recs, results, true, auditErr
	}
	// Deducting existing commitments shrinks Count, which can push a row
	// that cleared the floor in filterAndAdjustRecommendations back under it
	// (--min-count 5, a row of 6, and 5 matching recent commitments would
	// otherwise be purchased at 1). --min-count is a floor on what gets
	// bought, so it is re-applied to whatever the deduction left, not only
	// to the pre-deduction counts.
	processedRecs = applyMinCountFloor(adjustedRecs, cfg.MinCount)

	results, auditErr = processPurchaseLoop(ctx, processedRecs, region, isDryRun, serviceClient, cfg, runID)
	return processedRecs, results, true, auditErr
}

// checkDuplicatesForCSVRegion runs the duplicate check for a single
// (service, region) pair in CSV mode and reports whether the caller should
// still process that region (ok). The duplicate check is the only guard
// between a re-run and a double purchase, so a failed check must not fall
// back to the un-deduplicated counts on a purchase run: that would buy
// reserved capacity the account already owns. A dry run logs a loud warning
// and continues with the un-deduplicated counts (nothing is bought, so
// reporting fidelity wins); a purchase run refuses to spend and returns
// ok=false and the check's error, mirroring the fail-closed behavior of
// checkDuplicates on the non-CSV pipeline. An interrupt returns ok=false with a
// nil error.
func checkDuplicatesForCSVRegion(ctx context.Context, recs []common.Recommendation, serviceClient provider.ServiceClient, service common.ServiceType, region string, isDryRun bool) (adjustedRecs []common.Recommendation, ok bool, checkErr error) {
	adjustedRecs, err := adjustRecsForDuplicates(ctx, recs, serviceClient)
	if err == nil {
		return adjustedRecs, true, nil
	}
	if ctx.Err() != nil {
		// Interrupted: terminal in dry and real runs; runToolFromCSV stops on ctx.Err().
		return nil, false, nil
	}
	if !isDryRun {
		AppLogger.Printf("  ❌ Refusing to purchase %s/%s: could not check for existing RIs (%v). Skipping this region rather than risking a duplicate purchase.\n", getServiceDisplayName(service), region, err)
		return nil, false, err
	}
	AppLogger.Printf("  ⚠️  Warning: Could not check for existing RIs: %v (dry run; continuing with un-deduplicated counts)\n", err)
	return recs, true, nil
}

// refuseRegionRows records every row of a region that cannot be bought (cause)
// as a failed result with an audit row, so nothing refused vanishes from the
// report. A failed audit write stops the run, as in processPurchaseLoop.
func refuseRegionRows(recs []common.Recommendation, cause error, runID string, cfg Config) ([]common.PurchaseResult, error) {
	results := make([]common.PurchaseResult, 0, len(recs))
	for i := range recs {
		result := preconditionFailure(recs[i], fmt.Errorf("not purchased: %w", cause), false)
		results = append(results, result)
		if err := writePurchaseAuditRecord(runID, recs[i], result, "error", false, cfg.AuditLog); err != nil {
			return results, err
		}
	}
	return results, nil
}

// filterAndAdjustRecommendations applies filters, coverage, count override,
// the --min-count floor and the run-wide --max-instances cap to
// recommendations loaded from --input-csv.
//
// It returns an error when the cap cannot be enforced honestly; see
// requireRankingSignal.
func filterAndAdjustRecommendations(ctx context.Context, recs []common.Recommendation, csvModeCoverage float64, cfg Config) ([]common.Recommendation, error) {
	out, _, err := filterAndAdjustRecommendationsWithEvidence(ctx, recs, csvModeCoverage, cfg)
	return out, err
}

func filterAndAdjustRecommendationsWithEvidence(ctx context.Context, recs []common.Recommendation, csvModeCoverage float64, cfg Config) ([]common.Recommendation, map[string]int, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	engineData, err := engineVersionFetcher(ctx, cfg, !cfg.IncludeExtendedSupport && hasDatabaseRecs(recs))
	if err != nil {
		return nil, nil, err
	}
	if reqErr := requireFilterInputs(recs, cfg, engineData); reqErr != nil {
		return nil, nil, reqErr
	}

	// Apply filters (empty currentRegion since we're processing from CSV, not iterating regions).
	// Drop tracking is skipped on the CSV path (nil drops).
	originalCount := len(recs)
	recs = applyFilters(recs, &cfg, engineData.instanceVersions, engineData.versionInfo, "", nil)
	if len(recs) < originalCount {
		AppLogger.Printf("🔍 After filters: %d recs (filtered out %d)\n", len(recs), originalCount-len(recs))
	}

	// Apply intensive threshold gates (--min-savings-pct, --max-break-even-months)
	// before recording pre-sizing counts so dropped rows never contribute to
	// evidenced counts for surviving rows sharing the same identity key.
	recs = applyThresholdGates(recs, cfg)
	recs, preSizing := applyCSVSizingAndOverride(recs, csvModeCoverage, cfg)
	out, err := scoreAndLimitCSVRecs(recs, cfg)
	return out, preSizing, err
}

func applyCSVSizingAndOverride(recs []common.Recommendation, csvModeCoverage float64, cfg Config) (adjusted []common.Recommendation, preSizing map[string]int) {
	preSizing = recordPreSizingCounts(recs)
	// Apply sizing — target-coverage if set, otherwise coverage.
	// Coverage 100% is a no-op (early-returned inside ApplyCoverage), but
	// --target-coverage always applies even at coverage 100%, so the
	// CSV-path short-circuit is conditional on TargetCoverage == 0.
	if cfg.TargetCoverage > 0 || csvModeCoverage < 100 {
		beforeSize := len(recs)
		recs = applySizing(recs, cfg, csvModeCoverage, nil)
		if cfg.TargetCoverage > 0 {
			AppLogger.Printf("🎯 Applying %.1f%% target-coverage: %d recs selected (from %d)\n", cfg.TargetCoverage, len(recs), beforeSize)
		} else {
			AppLogger.Printf("📈 Applying %.1f%% coverage: %d recs selected (from %d)\n", csvModeCoverage, len(recs), beforeSize)
		}
	}

	// Apply count override if specified
	if cfg.OverrideCount > 0 {
		recs = applyCountOverrideWithEvidence(recs, cfg.OverrideCount, preSizing)
	}
	return recs, preSizing
}

// requireFilterInputs fails when the data the filters need is missing: RDS
// inventory for the extended-support exclusion, and account names for
// name-based account filters.
func requireFilterInputs(recs []common.Recommendation, cfg Config, engineData engineVersionData) error {
	if err := requireRegionInventory(recs, cfg, engineData); err != nil {
		return err
	}
	return requireResolvedAccountNames(recs, &cfg)
}

// processPurchaseLoop processes purchases for a single region (used by CSV
// mode). runID groups every recommendation processed across the whole CSV
// run into one audit trail, matching how executePurchasePipeline (the main
// pipeline) generates one runID per invocation. Confirmation is not asked
// here: prepareCSVPurchaseRun confirms once for the whole run before this
// loop is reached.
func processPurchaseLoop(ctx context.Context, recs []common.Recommendation, region string, isDryRun bool, serviceClient provider.ServiceClient, cfg Config, runID string) ([]common.PurchaseResult, error) {
	results := make([]common.PurchaseResult, 0, len(recs))

	for j := range recs {
		if stopRequested(ctx) {
			log.Printf("Shutdown requested; skipping %d remaining recommendation(s) in %s", len(recs)-j, region)
			break
		}

		if err := probeAuditLog(isDryRun, cfg.AuditLog); err != nil {
			return results, err
		}

		rec := recs[j]
		label := purchaseRegionLabel(rec, region)
		AppLogger.Printf("    [%d/%d] Processing: %s %s\n", j+1, len(recs), rec.Service, rec.ResourceType)
		AppLogger.Printf("    💳 Purchasing %d instances\n", rec.Count)

		result, status, attempted := runOnePurchase(ctx, rec, label, region, j+1, isDryRun, serviceClient, cfg)

		// Audit first, then the rate-limit delay: a Ctrl-C during the delay
		// must not lose the record of a purchase that already completed.
		results = append(results, result)
		auditErr := writePurchaseAuditRecord(runID, rec, result, status, isDryRun, cfg.AuditLog)
		logPurchaseOutcome(result)
		if auditErr != nil {
			return results, auditErr
		}
		if stopErr := unknownOutcomeStop(result); stopErr != nil {
			return results, stopErr
		}

		// Rate-limit delay between real purchases; returns at once on Ctrl-C.
		if attempted && j < len(recs)-1 {
			waitBetweenPurchases(ctx)
		}
	}

	return results, nil
}

// runOnePurchase validates and then dry-runs or executes one CSV-path
// recommendation. attempted reports whether a real purchase call was made.
func runOnePurchase(ctx context.Context, rec common.Recommendation, label, region string, index int, isDryRun bool, serviceClient provider.ServiceClient, cfg Config) (result common.PurchaseResult, status string, attempted bool) {
	if err := validatePurchasePreconditions(rec, region, cfg.CallerAccountID); err != nil {
		return preconditionFailure(rec, err, isDryRun), "error", false
	}
	if isDryRun {
		return createDryRunResult(rec, label, index, cfg), "skipped", false
	}
	// Detached from Ctrl-C for the same reason as in executePurchasePipeline.
	result = executePurchase(context.WithoutCancel(ctx), rec, label, index, serviceClient, cfg)
	return result, purchaseAuditStatus(result), true
}

func logPurchaseOutcome(result common.PurchaseResult) {
	if purchaseSucceeded(result) {
		AppLogger.Printf("    ✅ Success: %s\n", result.CommitmentID)
		return
	}
	errMsg := "unknown error"
	if result.Error != nil {
		errMsg = result.Error.Error()
	}
	AppLogger.Printf("    ❌ Failed: %s\n", errMsg)
}

// processCSVService runs every region of one service. A non-nil error is
// errAuditTrailLost or an unknown purchase outcome: the partial results are
// still returned, and the caller stops the service loop as well.
func processCSVService(ctx context.Context, awsCfg aws.Config, service common.ServiceType, regionRecs map[string][]common.Recommendation, isDryRun bool, cfg Config, runID string) (serviceRecs []common.Recommendation, serviceResults []common.PurchaseResult, auditErr error) {
	for region, recs := range regionRecs {
		if stopRequested(ctx) {
			log.Printf("Shutdown requested; skipping remaining regions for %s", getServiceDisplayName(service))
			break
		}

		AppLogger.Printf("\n  📍 Region: %s (%d recommendations)\n", region, len(recs))

		processedRecs, regionResults, ok, regionErr := processCSVRegionPurchases(ctx, awsCfg, service, region, recs, isDryRun, cfg, runID)
		if !ok {
			continue
		}
		serviceRecs = append(serviceRecs, processedRecs...)
		serviceResults = append(serviceResults, regionResults...)
		if regionErr != nil {
			return serviceRecs, serviceResults, regionErr
		}
	}
	return serviceRecs, serviceResults, nil
}

// hasDatabaseRecs reports whether any recommendation is one the extended-support
// exclusion applies to (the same *common.DatabaseDetails test the adjuster uses).
func hasDatabaseRecs(recs []common.Recommendation) bool {
	for i := range recs {
		if d, ok := recs[i].Details.(*common.DatabaseDetails); ok && d != nil {
			return true
		}
	}
	return false
}
