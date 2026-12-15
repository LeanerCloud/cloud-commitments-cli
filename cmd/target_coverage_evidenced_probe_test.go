package main

import (
	"testing"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/LeanerCloud/cloud-commitments-go/providers/aws/recommendations"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTargetCoverageProbe_StandardDemandNeverExceedsEvidencedCount(t *testing.T) {
	for _, target := range []float64{10, 50, 80, 100} {
		for _, existing := range []float64{0, 20, 50} {
			ri := common.Recommendation{
				Provider: common.ProviderAWS, Service: common.ServiceEC2, Region: "us-east-1",
				ResourceType: "m5.large", CommitmentType: common.CommitmentReservedInstance,
				Term: common.Term1Year, PaymentOption: common.PaymentAllUpfront,
				Count: 10, RecommendedCount: 10,
				ExistingCoverageKnown: true, ExistingCoveragePct: existing, AverageInstancesUsedPerHour: 10,
			}
			sized := ApplyTargetCoverage([]common.Recommendation{ri}, target, nil)
			for _, rec := range sized {
				assert.LessOrEqual(t, rec.Count, evidencedCount(ri), "target=%.0f existing=%.0f", target, existing)
			}

			rds := common.Recommendation{
				Provider: common.ProviderAWS, Service: common.ServiceRDS, Region: "us-east-1",
				ResourceType: "db.m5.large", CommitmentType: common.CommitmentReservedInstance,
				Term: common.Term1Year, PaymentOption: common.PaymentAllUpfront,
				Count: 10, RecommendedCount: 10,
				Details: &common.DatabaseDetails{Engine: "mysql", AZConfig: "single-az"},
			}
			covMap := recommendations.PoolCoverageMap{
				"us-east-1:db.m5.large:mysql:singleaz": {Pct: existing, AvgInstancesPerHour: 10},
			}
			rdsSized, pre, err := applyCoverageAndOverridesWithEvidence([]common.Recommendation{rds}, Config{TargetCoverage: target}, covMap, nil, nil)
			require.NoError(t, err)
			for _, rec := range rdsSized {
				assert.LessOrEqual(t, rec.Count, evidencedCount(rds))
			}
			require.NoError(t, confirmOverRecommendedGate(rdsSized, pre, false, Config{}))
		}
	}
}

func TestTargetCoverageProbe_AboveRecommendedIsGatedBeforePurchase(t *testing.T) {
	// When AWS ROI-curated RecommendedCount (5) is below 30d avg demand (10),
	// ApplyTargetCoverage intentionally sizes up to floor(10*0.8)=8 (go#recfilter),
	// and the C1 gate refuses purchasing 8 without "buy 8 instead of 5".
	rec := common.Recommendation{
		Provider: common.ProviderAWS, Service: common.ServiceEC2, Region: "us-east-1",
		ResourceType: "m5.large", CommitmentType: common.CommitmentReservedInstance,
		Term: common.Term1Year, PaymentOption: common.PaymentAllUpfront,
		Count: 5, RecommendedCount: 5,
		ExistingCoverageKnown: true, ExistingCoveragePct: 0, AverageInstancesUsedPerHour: 10,
	}
	sized, pre, err := applyCoverageAndOverridesWithEvidence([]common.Recommendation{rec}, Config{TargetCoverage: 80}, nil, nil, nil)
	require.NoError(t, err)
	require.Len(t, sized, 1)
	assert.Equal(t, 8, sized[0].Count)

	err = confirmOverRecommendedGate(sized, pre, false, Config{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "buy 8 instead of 5")
	require.NoError(t, confirmOverRecommendedGate(sized, pre, false, Config{ConfirmOverRecommended: "buy 8 instead of 5"}))
}
