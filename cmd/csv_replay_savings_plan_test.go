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

func (s *awsFixtureStub) opCount(op string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for k, v := range s.received {
		if strings.HasSuffix(k, " "+op) {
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
			assert.Equal(t, 1, env.stub.opCount(spCreateOp), "run 1 buys the plan")

			for k, v := range tt.held {
				env.stub.fixtures[k] = v
			}
			env.log.Reset()
			env.run("report2.csv")

			assert.Equal(t, 1+tt.rebuys, env.stub.opCount(spCreateOp), "run 2 purchases")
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
