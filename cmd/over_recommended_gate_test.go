package main

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/LeanerCloud/cloud-commitments-go/pkg/scorer"
	"github.com/LeanerCloud/cloud-commitments-go/providers/aws/recommendations"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func overrideTestCSV(t *testing.T, body string) string {
	t.Helper()
	return writeTestRecommendationsCSV(t, "Service,Region,ResourceType,Engine,Deployment,Count,Term,PaymentOption,Account,EstimatedSavings,AverageInstancesUsedPerHour\n"+body)
}

func mockOverRecommendedTerminal(t *testing.T, isTTY bool, input string) {
	t.Helper()
	origTTY, origReader := isStdinTerminal, overRecommendedPromptReader
	isStdinTerminal = func() bool { return isTTY }
	overRecommendedPromptReader = func() io.Reader { return strings.NewReader(input) }
	t.Cleanup(func() {
		isStdinTerminal, overRecommendedPromptReader = origTTY, origReader
	})
}

func TestCSV_CoverageShrinkThenOverrideRestore_PassesAndLeavesRecommendedCountBlank(t *testing.T) {
	origCfg := toolCfg
	defer func() { toolCfg = origCfg }()
	isolateAWSEnv(t)

	for _, mode := range []string{"coverage50", "target-coverage"} {
		t.Run(mode, func(t *testing.T) {
			csvPath := overrideTestCSV(t, "rds,us-east-1,db.t3.small,postgres,single-az,10,1yr,all-upfront,"+defaultTestAccount+",500,8\n")
			reportPath := filepath.Join(t.TempDir(), "report.csv")
			cfg := Config{
				CSVInput: csvPath, CSVOutput: reportPath,
				AuditLog: filepath.Join(t.TempDir(), "audit.jsonl"),
				Coverage: 50, OverrideCount: 10,
			}
			if mode == "target-coverage" {
				recs := []common.Recommendation{{
					Provider: common.ProviderAWS, Account: defaultTestAccount,
					Service: common.ServiceEC2, Region: "us-east-1", ResourceType: "m5.large",
					CommitmentType: common.CommitmentReservedInstance,
					Term:           common.Term1Year, PaymentOption: common.PaymentAllUpfront,
					Count: 10, ExistingCoverageKnown: true, AverageInstancesUsedPerHour: 10,
				}}
				sized, pre, err := applyCoverageAndOverridesWithEvidence(recs, Config{TargetCoverage: 50, OverrideCount: 10}, nil, nil, nil)
				require.NoError(t, err)
				require.Len(t, sized, 1)
				assert.Equal(t, 10, sized[0].Count)
				assert.Zero(t, sized[0].RecommendedCount)
				require.NoError(t, confirmOverRecommendedGate(sized, pre, false, Config{TargetCoverage: 50, OverrideCount: 10}))
				return
			}
			require.NoError(t, runToolFromCSV(context.Background(), cfg))

			header, rows := readPurchaseReport(t, reportPath)
			require.Len(t, rows, 1)
			assert.Equal(t, []string{"10"}, reportColumn(t, header, rows, "Count"))
			assert.Equal(t, []string{""}, reportColumn(t, header, rows, "RecommendedCount"))
		})
	}
}

func TestCSV_OverrideAbovePreSizing_GateBehavior(t *testing.T) {
	origCfg := toolCfg
	defer func() { toolCfg = origCfg }()
	isolateAWSEnv(t)

	csvBody := "rds,us-east-1,db.t3.small,postgres,single-az,10,1yr,all-upfront,123456789012,500,\n"
	for _, tc := range []struct {
		name, phrase string
		wantErr      bool
	}{
		{"non-TTY without flag", "", true},
		{"exact match", "buy 12 instead of 10", false},
		{"leading/trailing whitespace", "  buy 12 instead of 10 \n", false},
		{"wrong case rejected", "Buy 12 instead of 10", true},
		{"extra internal space rejected", "buy  12 instead of 10", true},
		{"wrong count rejected", "buy 12 instead of 5", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := Config{
				CSVInput: overrideTestCSV(t, csvBody), CSVOutput: filepath.Join(dir, "report.csv"),
				AuditLog: filepath.Join(dir, "audit.jsonl"), Coverage: 50, OverrideCount: 12,
				ConfirmOverRecommended: tc.phrase,
			}
			err := runToolFromCSV(context.Background(), cfg)
			if tc.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "buy 12 instead of 10")
				assertNoPurchaseOutput(t, cfg)
				return
			}
			require.NoError(t, err)
			_, rows := readPurchaseReport(t, cfg.CSVOutput)
			require.Len(t, rows, 1)
		})
	}
}

func TestTTYPrompt_AcceptsExactAndRefusesMismatch(t *testing.T) {
	recs := []common.Recommendation{{
		Provider: common.ProviderAWS, Service: common.ServiceEC2, Region: "us-east-1",
		ResourceType: "m5.large", Term: common.Term1Year, PaymentOption: common.PaymentAllUpfront,
		Count: 8, RecommendedCount: 5,
	}}
	pre := map[string]int{recRowIdentityKey(recs[0]): 5}

	t.Run("accepts exact phrase with whitespace", func(t *testing.T) {
		mockOverRecommendedTerminal(t, true, "  buy 8 instead of 5  \n")
		require.NoError(t, confirmOverRecommendedGate(recs, pre, false, Config{}))
	})
	t.Run("refuses mismatch or empty", func(t *testing.T) {
		for _, in := range []string{"buy  8 instead of 5\n", "Buy 8 instead of 5\n", "\n"} {
			mockOverRecommendedTerminal(t, true, in)
			err := confirmOverRecommendedGate(recs, pre, false, Config{})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "buy 8 instead of 5")
		}
	})
	t.Run("purchase remains TTY-only even with matching confirm-over-recommended", func(t *testing.T) {
		dir := t.TempDir()
		cfg := Config{
			CallerAccountID: defaultTestAccount, AuditLog: filepath.Join(dir, "audit.jsonl"),
			CSVOutput: filepath.Join(dir, "report.csv"), ConfirmOverRecommended: "buy 8 instead of 5",
		}
		setConfirmationStdin(t, "yes\n")
		out := captureAppOutput(t, func() {
			require.NoError(t, runPurchaseAndReportWithEvidence(context.Background(), aws.Config{}, scorer.ScoredResult{Passed: recs}, false, cfg, nil, pre))
		})
		assert.Contains(t, out, "Purchase canceled")
		assertNoPurchaseOutput(t, cfg)
	})
}

func TestLiveRegionRecs_OverrideAggregationAndGate(t *testing.T) {
	awsCfg, _ := newAWSFixtureConfig(t)
	fixtures := []common.Recommendation{
		{
			Provider: common.ProviderAWS, Service: common.ServiceElastiCache, Region: "us-east-1",
			ResourceType: "cache.m5.large", Term: common.Term1Year, PaymentOption: common.PaymentAllUpfront,
			Count: 10, RecommendedCount: 10, EstimatedSavings: 100,
		},
		{
			Provider: common.ProviderAWS, Service: common.ServiceElastiCache, Region: "us-east-1",
			ResourceType: "cache.c5.large", Term: common.Term1Year, PaymentOption: common.PaymentAllUpfront,
			Count: 4, RecommendedCount: 4, EstimatedSavings: 50,
		},
	}
	client := &MockRecommendationsClient{}
	client.On("GetRecommendations", mock.Anything, mock.Anything).Return(fixtures, nil)

	t.Run("coverage 50 then override 4 passes without phrase", func(t *testing.T) {
		cfg := Config{Coverage: 50, OverrideCount: 4, Regions: []string{"us-east-1"}, IncludeExtendedSupport: true}
		recs, _, pre, err := fetchAllRecsWithEvidence(context.Background(), awsCfg, client, NewAccountAliasCache(awsCfg),
			[]common.ServiceType{common.ServiceElastiCache}, engineVersionData{}, cfg, recommendations.PoolCoverageMap(nil))
		require.NoError(t, err)
		require.NoError(t, confirmOverRecommendedGate(recs, pre, true, cfg))
	})

	t.Run("override 8 aggregates only offending cache.c5.large (8 instead of 4)", func(t *testing.T) {
		cfg := Config{Coverage: 50, OverrideCount: 8, Regions: []string{"us-east-1"}, IncludeExtendedSupport: true}
		recs, _, pre, err := fetchAllRecsWithEvidence(context.Background(), awsCfg, client, NewAccountAliasCache(awsCfg),
			[]common.ServiceType{common.ServiceElastiCache}, engineVersionData{}, cfg, recommendations.PoolCoverageMap(nil))
		require.NoError(t, err)
		scored := scoreLimitAndDisplay(recs, cfg, nil, nil)
		err = runPurchaseAndReportWithEvidence(context.Background(), awsCfg, scored, true, cfg, nil, pre)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "buy 8 instead of 4")

		cfg.ConfirmOverRecommended = "buy 8 instead of 4"
		require.NoError(t, confirmOverRecommendedGate(scored.Passed, pre, true, cfg))
	})

	t.Run("max-instances capping back within recommended passes without phrase", func(t *testing.T) {
		cfg := Config{Coverage: 100, OverrideCount: 8, MaxInstances: 4, Regions: []string{"us-east-1"}, IncludeExtendedSupport: true}
		sized, pre, err := applyCoverageAndOverridesWithEvidence([]common.Recommendation{fixtures[1]}, cfg, nil, nil, nil)
		require.NoError(t, err)
		require.NoError(t, confirmOverRecommendedGate(ApplyInstanceLimit(sized, cfg.MaxInstances), pre, true, cfg))
	})
}

func TestOverRecommendedGate_DuplicateKeysAndExemptSP(t *testing.T) {
	sp := common.Recommendation{Provider: common.ProviderAWS, Service: common.ServiceSavingsPlansCompute, Region: "us-east-1", ResourceType: "Compute", Count: 1}
	spByType := common.Recommendation{Provider: common.ProviderAWS, Service: "legacy-sp", CommitmentType: common.CommitmentSavingsPlan, Region: "us-east-1", Count: 1}
	r1 := common.Recommendation{Provider: common.ProviderAWS, Service: common.ServiceRDS, Region: "us-east-1", ResourceType: "db.t3.small", Term: common.Term1Year, PaymentOption: common.PaymentAllUpfront, Count: 3}
	r2 := r1
	pre := recordPreSizingCounts([]common.Recommendation{sp, spByType, r1, r2})
	assert.Equal(t, 3, pre[recRowIdentityKey(r1)], "preSizing must store max, not sum, per identity key")

	// Surviving duplicate rows each <= max (2 <= 3) summing above max (4 > 3) refuse with 4 instead of 3.
	r1.Count, r2.Count = 2, 2
	err := confirmOverRecommendedGate([]common.Recommendation{sp, spByType, r1, r2}, pre, false, Config{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "buy 4 instead of 3")

	// Dropped duplicate-key row (Count=10 dropped by --min-savings-pct) + surviving row (Count=2) overridden to 8 refuses with 8 instead of 2.
	origCfg := toolCfg
	defer func() { toolCfg = origCfg }()
	isolateAWSEnv(t)
	csvPath := writeTestRecommendationsCSV(t, "Service,Region,ResourceType,Engine,Deployment,Count,Term,PaymentOption,Account,EstimatedSavings,SavingsPercentage\n"+
		"rds,us-east-1,db.t3.small,postgres,single-az,10,1yr,all-upfront,"+defaultTestAccount+",50,5\n"+
		"rds,us-east-1,db.t3.small,postgres,single-az,2,1yr,all-upfront,"+defaultTestAccount+",200,25\n")
	err = runToolFromCSV(context.Background(), Config{
		CSVInput: csvPath, CSVOutput: filepath.Join(t.TempDir(), "r.csv"),
		AuditLog: filepath.Join(t.TempDir(), "a.jsonl"), Coverage: 100,
		MinSavingsPct: 10, OverrideCount: 8,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "buy 8 instead of 2")

	// Dropped duplicate-key row via --max-instances keeps max single-row preSizing (2), refusing 8 instead of 2.
	d1 := common.Recommendation{Provider: common.ProviderAWS, Service: common.ServiceRDS, Region: "us-east-1", ResourceType: "db.t3.small", Term: common.Term1Year, PaymentOption: common.PaymentAllUpfront, Count: 2, EstimatedSavings: 10}
	d2 := d1
	d2.EstimatedSavings = 200
	preMax := recordPreSizingCounts([]common.Recommendation{d1, d2})
	over := applyCountOverrideWithEvidence([]common.Recommendation{d1, d2}, 8, preMax)
	capped, capErr := scoreAndLimitCSVRecs(over, Config{MaxInstances: 8})
	require.NoError(t, capErr)
	err = confirmOverRecommendedGate(capped, preMax, false, Config{OverrideCount: 8})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "buy 8 instead of 2")
}

func TestOverRecommendedGate_TypedNilDetailsAccountNameAndDryRunTTY(t *testing.T) {
	// Typed-nil ServiceDetails must not panic.
	for _, details := range []common.ServiceDetails{
		(*common.ComputeDetails)(nil),
		(*common.DatabaseDetails)(nil),
		(*common.CacheDetails)(nil),
		(*common.SearchDetails)(nil),
		(*common.DataWarehouseDetails)(nil),
	} {
		rec := common.Recommendation{Service: common.ServiceRDS, Region: "us-east-1", ResourceType: "db.t3.small", Details: details, Count: 2}
		assert.NotPanics(t, func() { _ = recRowIdentityKey(rec) })
	}

	// Blank Account with distinct AccountName must not collide.
	a := common.Recommendation{Service: common.ServiceRDS, AccountName: "prod", Region: "us-east-1", ResourceType: "db.t3.small", Count: 10}
	b := common.Recommendation{Service: common.ServiceRDS, AccountName: "staging", Region: "us-east-1", ResourceType: "db.t3.small", Count: 2}
	assert.NotEqual(t, recRowIdentityKey(a), recRowIdentityKey(b))

	// Dry run on a TTY never prompts or reads stdin.
	origTTY, origReader := isStdinTerminal, overRecommendedPromptReader
	isStdinTerminal = func() bool { return true }
	overRecommendedPromptReader = func() io.Reader {
		t.Fatal("dry run must not read stdin")
		return nil
	}
	t.Cleanup(func() { isStdinTerminal, overRecommendedPromptReader = origTTY, origReader })

	rec := common.Recommendation{Provider: common.ProviderAWS, Service: common.ServiceEC2, Region: "us-east-1", ResourceType: "m5.large", Count: 8, RecommendedCount: 5}
	err := confirmOverRecommendedGate([]common.Recommendation{rec}, map[string]int{recRowIdentityKey(rec): 5}, true, Config{OverrideCount: 8})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "buy 8 instead of 5")
}
