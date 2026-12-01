package main

import (
	"testing"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// handWrittenSP is a Savings Plan row as an operator might type it: the purchase
// reads Details only, so whatever the ResourceType and Region columns say must
// not change which held plan the row is matched against.
func handWrittenSP(planType, family, region string, mut func(*common.Recommendation)) common.Recommendation {
	rec := spRecFixture(planType, family, region)
	mut(&rec)
	return rec
}

func TestCSVReplay_SavingsPlansHandWrittenRows(t *testing.T) {
	tests := []struct {
		name string
		row  common.Recommendation
		// offering and held are the plan the API sells and the account holds.
		offeringType, offeringFamily, offeringRegion string
		heldType, heldFamily, heldRegion             string
	}{
		{name: "plan type spelled Sagemaker", offeringType: "SageMaker", heldType: "SageMaker",
			row: handWrittenSP("Compute", "", "", func(r *common.Recommendation) {
				r.Service = common.ServiceSavingsPlansSageMaker
				r.ResourceType = "Sagemaker"
				r.Details = &common.SavingsPlanDetails{PlanType: "Sagemaker", HourlyCommitment: 2}
			})},
		{name: "Compute row with a Region column", offeringType: "Compute", heldType: "Compute", heldRegion: "us-east-1",
			row: handWrittenSP("Compute", "", "", func(r *common.Recommendation) { r.Region = "us-east-1" })},
		{name: "Compute row with a DetailsRegion", offeringType: "Compute", heldType: "Compute", heldRegion: "us-east-1",
			row: handWrittenSP("Compute", "", "", func(r *common.Recommendation) {
				r.Details = &common.SavingsPlanDetails{PlanType: "Compute", HourlyCommitment: 2, Region: "eu-west-1"}
			})},
		{name: "Compute row with a stray ResourceType", offeringType: "Compute", heldType: "Compute", heldRegion: "us-east-1",
			row: handWrittenSP("Compute", "", "", func(r *common.Recommendation) { r.ResourceType = "m5.large" })},
		{name: "EC2 Instance Region column differs from DetailsRegion",
			offeringType: "EC2Instance", offeringFamily: "m5", offeringRegion: "eu-west-1",
			heldType: "EC2Instance", heldFamily: "m5", heldRegion: "eu-west-1",
			row: handWrittenSP("EC2Instance", "m5", "eu-west-1", func(r *common.Recommendation) { r.Region = "us-east-1" })},
		{name: "EC2 Instance row with a stray ResourceType",
			offeringType: "EC2Instance", offeringFamily: "m5", offeringRegion: "eu-west-1",
			heldType: "EC2Instance", heldFamily: "m5", heldRegion: "eu-west-1",
			row: handWrittenSP("EC2Instance", "m5", "eu-west-1", func(r *common.Recommendation) { r.ResourceType = "EC2Instance:c5" })},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newCSVPurchaseEnvFor(t, spCSV(t, tt.row), spOfferingFixture(tt.offeringType, tt.offeringFamily, tt.offeringRegion))
			env.run("report1.csv")
			require.Equal(t, 1, env.stub.createCount(), "run 1 buys the plan")

			for k, v := range heldPlan(tt.heldType, tt.heldFamily, tt.heldRegion) {
				env.stub.fixtures[k] = v
			}
			env.run("report2.csv")
			assert.Equal(t, 1, env.stub.createCount(), "the held plan must suppress the row")
		})
	}
}

// An EC2 Instance row with an offering ID but no family cannot be matched against
// a held plan, so a real run refuses it instead of buying it.
func TestCSVReplay_SavingsPlansEC2InstanceWithoutFamilyIsRefused(t *testing.T) {
	row := handWrittenSP("EC2Instance", "", "eu-west-1", func(r *common.Recommendation) {
		r.Details = &common.SavingsPlanDetails{PlanType: "EC2Instance", HourlyCommitment: 2, Region: "eu-west-1", OfferingID: "off-1"}
	})
	env := newCSVPurchaseEnvFor(t, spCSV(t, row), spOfferingFixture("EC2Instance", "m5", "eu-west-1"), heldPlan("EC2Instance", "m5", "eu-west-1"))
	env.expectPurchaseFailure = true
	env.run("report1.csv")

	assert.Zero(t, env.stub.createCount())
	assert.Contains(t, env.log.String(), "needs an instance family")
}
