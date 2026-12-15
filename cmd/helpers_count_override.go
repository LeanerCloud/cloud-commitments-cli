package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"golang.org/x/term"
)

var (
	isStdinTerminal = func() bool {
		return term.IsTerminal(int(os.Stdin.Fd())) //nolint:gosec // G115: uintptr->int for file descriptor; FD values are always small positive integers
	}
	overRecommendedPromptReader = func() io.Reader { return os.Stdin }
)

// ApplyCountOverride replaces the count on every count-denominated
// recommendation with overrideCount, rescaling the money that count derives so
// the row describes the quantity the run will actually buy.
//
// EstimatedSavings, CommitmentCost, OnDemandCost and RecurringMonthlyCost are
// whole-row totals for the count the provider proposed, so replacing Count
// alone leaves the row claiming the money of a quantity nobody will buy
// (#1844). The scaling goes through common.ScaleRecommendationCosts, the same
// helper ApplyInstanceLimit and the coverage paths use, so the arithmetic
// cannot drift between the flags. ProjectedCoverage / ProjectedUtilization and
// a Redshift NumberOfNodes are count-linear, so refreshCountLinear re-derives
// them from the new Count (#1845).
//
// Savings Plans are left entirely alone, Count included. The flag is
// documented as an override for "all selected RIs", an SP commitment is
// dollar-denominated rather than count-denominated, its Count is a fixed
// placeholder 1 set by the parser, and the SP purchase call reads
// HourlyCommitment rather than Count. Scaling an SP by an instance count would
// multiply the dollars actually committed by an unrelated number.
//
// A row with a non-positive Count is left alone for the same reason
// ApplyInstanceLimit never rescales one: there is no denominator to form a
// ratio from, and setting Count without scaling would reintroduce precisely
// the misstatement above.
//
// Scaling down is unambiguous. Scaling up past the quantity the provider's own
// figures cover is an extrapolation: unit prices are linear so CommitmentCost
// stays true, but savings only accrue on hours a matching resource actually
// runs, so units beyond the observed demand cost money and may save nothing.
// Those rows are reported rather than passed off as measured savings.
//
// Both call sites run this before the run-wide --max-instances cap, so a run
// using both flags scales once from the override ratio and once from the cap
// ratio, which compose to a single net ratio against the provider's figures.
func ApplyCountOverride(recs []common.Recommendation, overrideCount int32) []common.Recommendation {
	return applyCountOverrideWithEvidence(recs, overrideCount, nil)
}

func isSavingsPlanRow(rec common.Recommendation) bool {
	return isSavingsPlan(rec) || common.IsSavingsPlan(rec.Service)
}

func applyCountOverrideWithEvidence(recs []common.Recommendation, overrideCount int32, preSizing map[string]int) []common.Recommendation {
	if overrideCount <= 0 {
		return recs
	}
	result := make([]common.Recommendation, len(recs))
	var skippedSP, skippedNonPositive, extrapolated int
	for i := range recs {
		rec := recs[i]
		switch {
		case isSavingsPlanRow(rec):
			result[i] = rec
			skippedSP++
		case rec.Count <= 0:
			result[i] = rec
			skippedNonPositive++
		default:
			result[i] = common.ScaleRecommendationCosts(rec, float64(overrideCount)/float64(rec.Count))
			result[i].Count = int(overrideCount)
			result[i] = refreshCountLinear(result[i])
			if int(overrideCount) > evidencedCountForRow(rec, preSizing) {
				extrapolated++
			}
		}
	}
	reportCountOverride(overrideCount, skippedSP, skippedNonPositive, extrapolated)
	return result
}

// evidencedCount is the largest count a recommendation's money figures are
// evidence for: the provider's own pre-sizing proposal when it recorded one,
// otherwise the count the row currently carries. RecommendedCount is populated
// only on the AWS RI path, so the fallback is what the --input-csv and
// non-AWS paths use.
func evidencedCount(rec common.Recommendation) int {
	if rec.RecommendedCount > rec.Count {
		return rec.RecommendedCount
	}
	return rec.Count
}

func evidencedCountForRow(rec common.Recommendation, preSizing map[string]int) int {
	ev := evidencedCount(rec)
	if pre := preSizing[recRowIdentityKey(rec)]; pre > ev {
		ev = pre
	}
	return ev
}

// recordPreSizingCounts captures each count-denominated row's evidenced count
// before sizing shrinks it, keyed by row identity so RecommendedCount (which
// CSV reports emit as AWS's pre-sizing count) stays untouched.
func recordPreSizingCounts(recs []common.Recommendation) map[string]int {
	counts := make(map[string]int, len(recs))
	for i := range recs {
		if isSavingsPlanRow(recs[i]) || recs[i].Count <= 0 {
			continue
		}
		key := recRowIdentityKey(recs[i])
		if ev := evidencedCount(recs[i]); ev > counts[key] {
			counts[key] = ev
		}
	}
	return counts
}

func mergePreSizingCounts(dst, src map[string]int) {
	for k, v := range src {
		if v > dst[k] {
			dst[k] = v
		}
	}
}

func recRowIdentityKey(rec common.Recommendation) string {
	detail := ""
	if rec.Details != nil {
		detail = computeDetailsIdentity(rec.Details)
	}
	return strings.Join([]string{
		strings.ToLower(string(rec.Provider)),
		rec.Account + "\x00" + rec.AccountName,
		string(rec.Service),
		rec.Region,
		rec.ResourceType,
		string(rec.Term),
		strings.ToLower(string(rec.PaymentOption)),
		detail,
	}, "\x1f")
}

func computeDetailsIdentity(d common.ServiceDetails) string {
	if v := reflect.ValueOf(d); !v.IsValid() || (v.Kind() == reflect.Ptr && v.IsNil()) {
		return ""
	}
	switch v := d.(type) {
	case *common.ComputeDetails:
		return fmt.Sprintf("%s|%s|%s|%s", v.Platform, v.Tenancy, v.Scope, v.AvailabilityZone)
	case common.ComputeDetails:
		return fmt.Sprintf("%s|%s|%s|%s", v.Platform, v.Tenancy, v.Scope, v.AvailabilityZone)
	}
	return d.GetDetailDescription()
}

func overRecommendedTotals(recs []common.Recommendation, preSizing map[string]int) (requested, recommended int) {
	reqByKey := make(map[string]int, len(recs))
	recByKey := make(map[string]int, len(recs))
	keys := make([]string, 0, len(recs))
	for i := range recs {
		rec := recs[i]
		if isSavingsPlanRow(rec) || rec.Count <= 0 {
			continue
		}
		key := recRowIdentityKey(rec)
		if _, seen := reqByKey[key]; !seen {
			keys = append(keys, key)
		}
		reqByKey[key] += rec.Count
		if rec.RecommendedCount > recByKey[key] {
			recByKey[key] = rec.RecommendedCount
		}
	}
	for _, key := range keys {
		req := reqByKey[key]
		ev := evidencedKeyCount(key, req, recByKey[key], preSizing)
		if req > ev {
			requested += req
			recommended += ev
		}
	}
	return requested, recommended
}

func evidencedKeyCount(key string, req, recCount int, preSizing map[string]int) int {
	if pre, ok := preSizing[key]; ok {
		if pre > recCount {
			return pre
		}
		return recCount
	}
	if recCount == 0 && preSizing == nil {
		return req
	}
	return recCount
}

// confirmOverRecommendedGate refuses buying above evidenced counts unless the
// operator supplies the exact confirmation phrase via --confirm-over-recommended
// or types it at an interactive terminal. Bare dry-run sizing reports (without
// --override-count or --confirm-over-recommended) are exempt so discovery runs
// such as --target-coverage with --rebuy-window-days complete non-interactively;
// real --purchase runs and dry-run --override-count runs are always gated.
func confirmOverRecommendedGate(recs []common.Recommendation, preSizing map[string]int, isDryRun bool, cfg Config) error {
	if isDryRun && cfg.OverrideCount <= 0 && cfg.ConfirmOverRecommended == "" {
		return nil
	}
	totalReq, totalRec := overRecommendedTotals(recs, preSizing)
	if totalReq <= totalRec {
		return nil
	}
	phrase := common.QuantityOverridePhrase(totalReq, totalRec)
	if common.CheckQuantityOverride(cfg.ConfirmOverRecommended, totalReq, totalRec) {
		return nil
	}
	if isDryRun || !isStdinTerminal() {
		return fmt.Errorf(
			"refusing purchase above recommended quantity (%d requested vs %d recommended); re-run interactively or pass --confirm-over-recommended %q",
			totalReq, totalRec, phrase,
		)
	}
	return promptOverRecommendedPhrase(totalReq, totalRec, phrase)
}

func promptOverRecommendedPhrase(totalReq, totalRec int, phrase string) error {
	fmt.Printf("\n⚠️  Requested quantity (%d) exceeds recommended quantity (%d).\n", totalReq, totalRec)
	fmt.Printf("Type %q to confirm: ", phrase)

	reader := bufio.NewReader(overRecommendedPromptReader())
	response, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("failed to read over-recommended confirmation: %w", err)
	}
	if !common.CheckQuantityOverride(response, totalReq, totalRec) {
		return fmt.Errorf("refusing purchase above recommended quantity: confirmation did not match %q", phrase)
	}
	return nil
}

// reportCountOverride names what --override-count could not honor and what it
// honored only by extrapolation. Nothing here is fatal, but every case would
// otherwise change or fail to change a money figure without telling anyone.
func reportCountOverride(overrideCount int32, skippedSP, skippedNonPositive, extrapolated int) {
	if skippedSP > 0 {
		AppLogger.Printf("⚠️  --override-count left %d Savings Plans recommendation(s) unchanged: an SP commitment is priced in dollars per hour, not in instances, so an instance count cannot size it.\n", skippedSP)
	}
	if skippedNonPositive > 0 {
		AppLogger.Printf("⚠️  --override-count left %d recommendation(s) with a non-positive count unchanged: there is no quantity to rescale their costs from.\n", skippedNonPositive)
	}
	if extrapolated > 0 {
		AppLogger.Printf("⚠️  --override-count=%d exceeds the quantity the provider's figures cover on %d recommendation(s). Their costs scale with the count and stay accurate, but the savings are extrapolated past the observed demand: instances beyond it are billed and may save nothing.\n", overrideCount, extrapolated)
	}
}
