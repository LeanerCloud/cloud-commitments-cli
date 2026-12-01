package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPurchaseRunSummary_SavingsPlanShowsHourlyCommitmentTermAndAccount(t *testing.T) {
	recs := []common.Recommendation{{
		Service:        common.ServiceSavingsPlansCompute,
		Count:          1,
		Term:           common.Term("1yr"),
		PaymentOption:  common.PaymentOption("no-upfront"),
		Details:        &common.SavingsPlanDetails{PlanType: "Compute", HourlyCommitment: 1000},
		CommitmentCost: 0,
	}}

	got := purchaseRunSummary(recs, "123456789012")

	assert.Contains(t, got, "1000 currency not reported/hour")
	assert.Contains(t, got, "1yr")
	assert.Contains(t, got, "no-upfront")
	assert.Contains(t, got, "123456789012")
	assert.Contains(t, got, "1 recommendation row(s)")
}

func TestPurchaseRunSummary_SmallHourlyCommitmentIsNotRoundedToZero(t *testing.T) {
	recs := []common.Recommendation{{Count: 1, Details: &common.SavingsPlanDetails{HourlyCommitment: 0.004, Currency: "usd"}}}
	assert.Contains(t, purchaseRunSummary(recs, "1"), "0.004 USD/hour")
}

// The CSV loader does not read the upfront or monthly columns, so a loaded
// all-upfront row must be reported as unknown, never as a zero total.
func TestPurchaseRunSummary_CSVLoadedAllUpfrontRowIsNotAFalseZero(t *testing.T) {
	csvPath := writeTestRecommendationsCSV(t, "Service,Region,ResourceType,Count,Engine,Term,PaymentOption,UpfrontPayment\n"+
		"rds,us-east-1,db.r5.24xlarge,50,mysql,3yr,all-upfront,4500000\n")
	recs, err := loadCSVRecommendations(csvPath, csvThresholdNeeds{})
	require.NoError(t, err)

	got := purchaseRunSummary(recs, "123456789012")

	assert.Contains(t, got, "unknown (1 row(s) have no upfront figure)")
	assert.Contains(t, got, "3yr")
	assert.NotContains(t, got, "Total upfront:           0.00")
}

func TestPurchaseRunSummary_TotalsUpfrontAndRecurringPerCurrency(t *testing.T) {
	monthly := 50.0
	recs := []common.Recommendation{
		{Count: 2, CommitmentCost: 100, CommitmentCurrency: "USD", RecurringMonthlyCost: &monthly},
		{Count: 1, CommitmentCost: 20, CommitmentCurrency: "EUR"},
	}

	got := purchaseRunSummary(recs, "")

	assert.Contains(t, got, "20.00 EUR + 100.00 USD")
	assert.Contains(t, got, "50.00 USD (1 row(s) have no monthly figure)")
	assert.Contains(t, got, "Paying account:          unknown")
}

// The CSV path used to confirm before resolving the paying account, so the
// prompt could not name it. A declined run must still have resolved it.
func TestPrepareCSVPurchaseRun_ResolvesCallerAccountBeforeConfirmation(t *testing.T) {
	isolateAWSEnv(t)
	calls := 0
	orig := callerAccountFetcher
	t.Cleanup(func() { callerAccountFetcher = orig })
	callerAccountFetcher = func(context.Context, aws.Config) (string, error) {
		calls++
		return "123456789012", nil
	}
	dir := t.TempDir()
	csvPath := filepath.Join(dir, "in.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte("Service,Region,ResourceType,Count,Engine,Term,PaymentOption\nrds,us-east-1,db.t3.small,2,mysql,1yr,no-upfront\n"), 0o600))
	cfg := Config{CSVInput: csvPath, AuditLog: filepath.Join(dir, "audit.jsonl"), Coverage: 100}

	setConfirmationStdin(t, "no\n")
	stdout := os.Stdout
	t.Cleanup(func() { os.Stdout = stdout })
	r, w, pipeErr := os.Pipe()
	require.NoError(t, pipeErr)
	os.Stdout = w
	recs, _, outCfg, _, err := prepareCSVPurchaseRun(context.Background(), cfg, 100, false)
	os.Stdout = stdout
	require.NoError(t, w.Close())
	printed, readErr := io.ReadAll(r)
	require.NoError(t, readErr)
	assert.Contains(t, string(printed), "db.t3.small", "the recommendation table must precede the prompt")

	require.NoError(t, err)
	assert.Empty(t, recs, "declined")
	assert.Equal(t, 1, calls, "caller account must be resolved before the prompt")
	assert.Equal(t, "123456789012", outCfg.CallerAccountID)
}
