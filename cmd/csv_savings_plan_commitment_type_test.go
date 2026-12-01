package main

import (
	"context"
	"testing"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// loadSPAndRDSFromWriter writes a Savings Plan and an RDS row with the real
// report writer and loads them back with the real loader, so nothing here sets
// CommitmentType by hand.
func loadSPAndRDSFromWriter(t *testing.T, rdsCount int) (sp, rds common.Recommendation) {
	t.Helper()
	rdsRow := common.Recommendation{
		Provider: common.ProviderAWS, Service: common.ServiceRDS, Region: "us-east-1", ResourceType: "db.m5.large",
		Count: rdsCount, Term: "1yr", PaymentOption: "no-upfront", EstimatedSavings: 5,
		Details: &common.DatabaseDetails{Engine: "postgres", AZConfig: "single-az", InstanceClass: "db.m5.large"},
	}
	csv := spCSV(t, spRecFixture("Compute", "", ""), rdsRow)
	recs, err := loadRecommendationsFromCSV(writeTestRecommendationsCSV(t, csv))
	require.NoError(t, err)
	require.Len(t, recs, 2)
	for _, r := range recs {
		if common.IsSavingsPlan(r.Service) {
			sp = r
		} else {
			rds = r
		}
	}
	return sp, rds
}

func TestCSVSavingsPlanRowCarriesCommitmentType(t *testing.T) {
	sp, rds := loadSPAndRDSFromWriter(t, 5)
	assert.Equal(t, common.CommitmentSavingsPlan, sp.CommitmentType)
	assert.NotEqual(t, common.CommitmentSavingsPlan, rds.CommitmentType)
}

func TestCSVSavingsPlanRowSurvivesMinCount(t *testing.T) {
	sp, rds := loadSPAndRDSFromWriter(t, 5)
	got := applyMinCountFloor([]common.Recommendation{sp, rds}, 2)
	require.Len(t, got, 2)
	assert.True(t, common.IsSavingsPlan(got[0].Service) || common.IsSavingsPlan(got[1].Service))
}

func TestCSVSavingsPlanRowDoesNotSpendInstanceBudget(t *testing.T) {
	isolateAWSEnv(t)
	sp, rds := loadSPAndRDSFromWriter(t, 5)
	var (
		got []common.Recommendation
		err error
	)
	captureAppOutput(t, func() {
		got, err = filterAndAdjustRecommendations(context.Background(), []common.Recommendation{sp, rds}, 100.0, Config{MaxInstances: 5})
	})
	require.NoError(t, err)
	require.Len(t, got, 2)
	for _, r := range got {
		if r.Service == common.ServiceRDS {
			assert.Equal(t, 5, r.Count)
		}
	}
}
