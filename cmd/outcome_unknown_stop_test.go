package main

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// spHookLostResponse answers CreateSavingsPlan with a server error: the request
// may have been processed, so the library reports an unknown outcome.
func spHookLostResponse() *hookTransport {
	h := &hookTransport{}
	h.handle = func(r *http.Request) (int, string) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/CreateSavingsPlan"):
			return http.StatusInternalServerError, `{"__type":"InternalServerException","message":"lost by fixture"}`
		case strings.HasSuffix(r.URL.Path, "/DescribeSavingsPlans"):
			return http.StatusOK, `{"savingsPlans":[]}`
		}
		return http.StatusBadRequest, `{"__type":"ValidationException","message":"unexpected call"}`
	}
	return h
}

// The CLI sends no client token, so a Savings Plan whose response was lost may
// exist at AWS. The run must stop before buying anything else and tell the
// operator not to re-run, whichever purchase path it took.
func TestUnknownOutcomeStopsRun(t *testing.T) {
	paths := map[string]func(*testing.T, *hookTransport, Config, []common.Recommendation) error{
		"main path": func(_ *testing.T, h *hookTransport, cfg Config, recs []common.Recommendation) error {
			return executeAndReport(context.Background(), hookedAWSConfig(h), recs, false, "run-1", cfg, nil)
		},
		"csv path": func(_ *testing.T, h *hookTransport, cfg Config, recs []common.Recommendation) error {
			return runCSVPurchases(context.Background(), hookedAWSConfig(h), recs, false, cfg, "run-1")
		},
	}
	for name, run := range paths {
		t.Run(name, func(t *testing.T) {
			t.Setenv("DISABLE_PURCHASE_DELAY", "true")
			out := captureAppLog(t)
			cfg := auditCfg(t)
			h := spHookLostResponse()

			err := run(t, h, cfg, []common.Recommendation{offeringSP("o-1", 1), offeringSP("o-2", 2)})

			require.ErrorIs(t, err, common.ErrOutcomeUnknown)
			assert.Equal(t, 1, h.count("/CreateSavingsPlan"), "nothing may be bought after an unknown outcome")
			assert.Contains(t, out.String(), "Do not re-run until you have checked your account")
			assert.Len(t, auditRows(t, cfg.AuditLog), 1, "the unknown purchase is audited before the run stops")
		})
	}
}

func TestDefiniteFailureDoesNotStopRun(t *testing.T) {
	t.Setenv("DISABLE_PURCHASE_DELAY", "true")
	captureAppLog(t)
	h := spHookFailing("o-1")

	err := executeAndReport(context.Background(), hookedAWSConfig(h), []common.Recommendation{offeringSP("o-1", 1), offeringSP("o-2", 2)}, false, "run-1", auditCfg(t), nil)

	require.ErrorIs(t, err, errPurchasesFailed)
	assert.NotErrorIs(t, err, common.ErrOutcomeUnknown)
	assert.Equal(t, 2, h.count("/CreateSavingsPlan"), "a definite rejection keeps the existing continue-and-fail behavior")
}
