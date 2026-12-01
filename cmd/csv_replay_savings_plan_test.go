package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests cover the Savings Plan half of the replay protection: a plan
// bought minutes ago must suppress the same recommendation on a re-run. Nothing
// here can buy anything: the real savingsplans client talks to awsFixtureStub.

const (
	spCreateOp   = "CreateSavingsPlan"
	spOneYearSec = 31536000
)

// spRecFixture is a Savings Plan recommendation shaped like the library parser's
// output: ResourceType is the plan type (plus ":<family>" for EC2 Instance
// plans) and Region is set for EC2 Instance plans only.
func spRecFixture(planType, family, region string) common.Recommendation {
	rec := common.Recommendation{
		Provider: common.ProviderAWS, CommitmentType: common.CommitmentSavingsPlan, Count: 1,
		Term: "1yr", PaymentOption: "no-upfront", EstimatedSavings: 10,
		Details: &common.SavingsPlanDetails{PlanType: planType, HourlyCommitment: 2, InstanceFamily: family, Region: region},
	}
	rec.ResourceType = planType
	if planType == "EC2Instance" {
		rec.Service = common.ServiceSavingsPlansEC2Instance
		rec.ResourceType += ":" + family
		rec.Region = region
	} else {
		rec.Service = common.ServiceSavingsPlansCompute
	}
	return rec
}

// spCSV renders recs through the real CSV report writer, the file a later run
// reads back with --input-csv.
func spCSV(t *testing.T, recs ...common.Recommendation) string {
	t.Helper()
	results := make([]common.PurchaseResult, len(recs))
	for i, rec := range recs {
		results[i] = common.PurchaseResult{Recommendation: rec, Success: true, Timestamp: time.Now()}
	}
	var buf bytes.Buffer
	require.NoError(t, writeMultiServiceCSV(&buf, results))
	return buf.String()
}

// spOfferingFixture answers the offering lookup for the one row of a test.
func spOfferingFixture(planType, family, region string) map[string]awsFixture {
	props := ""
	if planType == "EC2Instance" {
		props = fmt.Sprintf(`,"properties":[{"name":"instanceFamily","value":%q},{"name":"region","value":%q}]`, family, region)
	}
	return map[string]awsFixture{
		"savingsplans DescribeSavingsPlansOfferings": {body: fmt.Sprintf(`{"searchResults":[{"offeringId":"off-1","planType":%q,`+
			`"durationSeconds":%d,"paymentOption":"No Upfront"%s}]}`, planType, spOneYearSec, props)},
		"savingsplans " + spCreateOp: {body: `{"savingsPlanId":"sp-bought-1"}`},
	}
}

// heldPlan is a plan DescribeSavingsPlans reports, started minutes ago.
func heldPlan(planType, family, region string) map[string]awsFixture {
	fam := ""
	if family != "" {
		fam = fmt.Sprintf(`,"ec2InstanceFamily":%q`, family)
	}
	start := time.Now().UTC().Add(-5 * time.Minute)
	return map[string]awsFixture{"savingsplans DescribeSavingsPlans": {body: fmt.Sprintf(
		`{"savingsPlans":[{"savingsPlanId":"sp-bought-1","savingsPlanType":%q,"region":%q,"state":"active","start":%q,"end":%q%s}]}`,
		planType, region, start.Format(time.RFC3339), start.AddDate(1, 0, 0).Format(time.RFC3339), fam)}}
}

// createCount is the number of CreateSavingsPlan calls the stub received.
func (s *awsFixtureStub) createCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for k, v := range s.received {
		if strings.HasSuffix(k, " "+spCreateOp) {
			n += v
		}
	}
	return n
}

// TestCSVReplay_SavingsPlans runs a Savings Plan CSV twice. Run 2 sees the plan
// run 1 bought, as the account reports it live (a Compute plan carries a
// region), and must not buy again; the control rows prove the zero is caused by
// the match and that a held plan of one family does not absorb another.
func TestCSVReplay_SavingsPlans(t *testing.T) {
	tests := []struct {
		name     string
		row      common.Recommendation
		held     map[string]awsFixture
		rebuys   int
		wantDedn bool
	}{
		{name: "held Compute plan suppresses the repurchase", row: spRecFixture("Compute", "", ""),
			held: heldPlan("Compute", "", "us-east-1"), wantDedn: true},
		{name: "held EC2 Instance plan of the same family suppresses it", row: spRecFixture("EC2Instance", "m5", "eu-west-1"),
			held: heldPlan("EC2Instance", "m5", "eu-west-1"), wantDedn: true},
		{name: "held EC2 Instance plan of another family does not", row: spRecFixture("EC2Instance", "c5", "eu-west-1"),
			held: heldPlan("EC2Instance", "m5", "eu-west-1"), rebuys: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			details, ok := tt.row.Details.(*common.SavingsPlanDetails)
			require.True(t, ok)
			env := newCSVPurchaseEnvFor(t, spCSV(t, tt.row), spOfferingFixture(details.PlanType, details.InstanceFamily, details.Region))
			env.run("report1.csv")
			assert.Equal(t, 1, env.stub.createCount(), "run 1 buys the plan")

			for k, v := range tt.held {
				env.stub.fixtures[k] = v
			}
			env.log.Reset()
			env.run("report2.csv")

			assert.Equal(t, 1+tt.rebuys, env.stub.createCount(), "run 2 purchases")
			assert.Equal(t, tt.wantDedn, strings.Contains(env.log.String(), "instances → 0 instances"), "the dedup must be what removed the row")
			assert.NotContains(t, env.log.String(), "Could not check for existing RIs")
			assert.Zero(t, env.denyHits.Load())
		})
	}
}

// TestAdjustRecsForDuplicates_EC2InstanceFamilies feeds two live-shaped EC2
// Instance recommendations to the duplicate check with one m5 plan held: the
// check is a count budget per key, so only the c5 one may pass.
func TestAdjustRecsForDuplicates_EC2InstanceFamilies(t *testing.T) {
	awsCfg, stub := newAWSFixtureConfig(t)
	stub.fixtures["savingsplans DescribeSavingsPlans"] = heldPlan("EC2Instance", "m5", "eu-west-1")["savingsplans DescribeSavingsPlans"]
	recs := []common.Recommendation{spRecFixture("EC2Instance", "c5", "eu-west-1"), spRecFixture("EC2Instance", "m5", "eu-west-1")}

	adjusted, err := adjustRecsForDuplicates(context.Background(), recs, createServiceClient(common.ServiceSavingsPlansEC2Instance, awsCfg))

	require.NoError(t, err)
	var types []string
	for _, rec := range adjusted {
		if rec.Count > 0 {
			types = append(types, rec.ResourceType)
		}
	}
	assert.Equal(t, []string{"EC2Instance:c5"}, types)
}

// olderSPCSV is spCSV as an older release wrote it: no ResourceType, and no
// Region on an EC2 Instance row (its region lived in DetailsRegion only).
func olderSPCSV(t *testing.T, rec common.Recommendation) string {
	t.Helper()
	rec.ResourceType = ""
	rec.Region = ""
	return spCSV(t, rec)
}

func TestLoadRecommendationsFromCSV_StampsSavingsPlanIdentity(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		row        common.Recommendation
		wantType   string
		wantRegion string
	}{
		{"compute", spRecFixture("Compute", "", ""), "Compute", ""},
		{"compute ignores a DetailsRegion", func() common.Recommendation {
			rec := spRecFixture("Compute", "", "")
			rec.Details = &common.SavingsPlanDetails{PlanType: "Compute", HourlyCommitment: 2, Region: "eu-west-1"}
			return rec
		}(), "Compute", ""},
		{"ec2 instance carries family and region", spRecFixture("EC2Instance", "m5", "eu-west-1"), "EC2Instance:m5", "eu-west-1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recs, err := loadRecommendationsFromCSV(writeTestRecommendationsCSV(t, olderSPCSV(t, tt.row)))
			require.NoError(t, err)
			require.Len(t, recs, 1)
			assert.Equal(t, tt.wantType, recs[0].ResourceType)
			assert.Equal(t, tt.wantRegion, recs[0].Region)
		})
	}
}

func TestLoadRecommendationsFromCSV_KeepsWrittenSavingsPlanIdentity(t *testing.T) {
	t.Parallel()
	row := spRecFixture("EC2Instance", "m5", "eu-west-1")
	recs, err := loadRecommendationsFromCSV(writeTestRecommendationsCSV(t, spCSV(t, row)))
	require.NoError(t, err)
	require.Len(t, recs, 1)
	assert.Equal(t, "EC2Instance:m5", recs[0].ResourceType)
	assert.Equal(t, "eu-west-1", recs[0].Region)
}

// A CSV written before the library set the identity must be deduplicated too.
func TestCSVReplay_SavingsPlansOlderCSV(t *testing.T) {
	for _, row := range []common.Recommendation{spRecFixture("Compute", "", ""), spRecFixture("EC2Instance", "m5", "eu-west-1")} {
		details, ok := row.Details.(*common.SavingsPlanDetails)
		require.True(t, ok)
		t.Run(details.PlanType, func(t *testing.T) {
			env := newCSVPurchaseEnvFor(t, olderSPCSV(t, row), spOfferingFixture(details.PlanType, details.InstanceFamily, details.Region))
			env.run("report1.csv")
			require.Equal(t, 1, env.stub.createCount())

			family := details.InstanceFamily
			for k, v := range heldPlan(details.PlanType, family, details.Region) {
				env.stub.fixtures[k] = v
			}
			env.run("report2.csv")
			assert.Equal(t, 1, env.stub.createCount(), "the replayed older file must not buy again")
		})
	}
}

// An EC2 Instance Savings Plan's resource type is "EC2Instance:<family>"; the
// purchase ID built from it must stay free of the colon, as it is passed on as
// the commitment name and printed into reports and audit rows.
func TestGeneratePurchaseID_SavingsPlanResourceTypeHasNoColon(t *testing.T) {
	t.Parallel()
	rec := spRecFixture("EC2Instance", "m5", "eu-west-1")
	id := generatePurchaseID(rec, "eu-west-1", 1, false, 100)
	assert.NotContains(t, id, ":")
	assert.Contains(t, id, "EC2Instance-m5")
}
