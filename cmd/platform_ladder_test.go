package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	platformLadderConfigsFixture   = `{"configs":[{"id":"11111111-1111-4111-8111-111111111111","cloud_account_id":"22222222-2222-4222-8222-222222222222","provider":"aws","enabled":true,"mode":"email_approval","cadence":"daily","target_coverage":100,"buffer_fraction":0.1,"baseline_percentile":5,"lookback_days":30,"max_actions_per_run":10,"buffer_utilization_threshold":90,"created_at":"2026-11-01T00:00:00Z","updated_at":"2026-11-01T00:00:00Z"}]}`
	platformLadderRunsFixture      = `{"runs":[{"id":"33333333-3333-4333-8333-333333333333","config_id":"11111111-1111-4111-8111-111111111111","status":"planned","total_hourly_commit":"2.5","baseline_usd_hr":"100","target_usd_hr":"100","existing_usd_hr":"60","gap_usd_hr":"40","started_at":"2026-11-12T10:00:00Z","created_at":"2026-11-12T10:00:00Z","actions":[{"action":"purchase","layer":"compute-sp","rationale":"ramp step 0"}]}],"total_count":1}`
	platformLadderRunDetailFixture = `{"id":"33333333-3333-4333-8333-333333333333","config_id":"11111111-1111-4111-8111-111111111111","status":"planned","total_hourly_commit":"2.5","baseline_usd_hr":"100","target_usd_hr":"100","existing_usd_hr":"60","gap_usd_hr":"40","started_at":"2026-11-12T10:00:00Z","created_at":"2026-11-12T10:00:00Z","actions":[{"action":"purchase","layer":"compute-sp","rationale":"ramp step 0"}],"tranches":[{"id":"44444444-4444-4444-8444-444444444444","run_id":"33333333-3333-4333-8333-333333333333","config_id":"11111111-1111-4111-8111-111111111111","layer_type":"compute-sp","term":"1yr","payment_option":"no-upfront","amount_usd_hr":"2.5","revision":1,"status":"scheduled","run_status":"planned","scheduled_date":"2026-11-12T10:00:00Z","created_at":"2026-11-12T10:00:00Z"}]}`
	platformLadderTranchesFixture  = `{"events":[{"id":"44444444-4444-4444-8444-444444444444","run_id":"33333333-3333-4333-8333-333333333333","config_id":"11111111-1111-4111-8111-111111111111","layer_type":"compute-sp","term":"1yr","payment_option":"no-upfront","amount_usd_hr":"2.5","revision":1,"status":"scheduled","run_status":"planned","scheduled_date":"2026-11-12T10:00:00Z","created_at":"2026-11-12T10:00:00Z"}],"total_usd_hr":"2.5","total_count":1}`
)

func platformLadderMock(t *testing.T, fn func(*http.Request) (int, string)) *[]string {
	t.Helper()
	old := platformPlanHTTPClient
	t.Cleanup(func() { platformPlanHTTPClient = old })
	var seen []string
	platformPlanHTTPClient = &http.Client{Transport: platformPlanTransport(func(r *http.Request) (*http.Response, error) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, platformPlanTestKey, r.Header.Get("X-API-Key"))
		seen = append(seen, r.URL.Path+"?"+r.URL.RawQuery)
		code, body := fn(r)
		return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: &platformPlanBody{data: body}, Request: r}, nil
	})}
	return &seen
}

func runPlatformLadder(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	grp, _, err := rootCmd.Find([]string{"platform-ladder"})
	require.NoError(t, err)
	for _, sub := range grp.Commands() {
		for _, name := range []string{"format", "account-id", "provider", "after-created-at", "after-id"} {
			if f := sub.Flags().Lookup(name); f != nil {
				require.NoError(t, f.Value.Set(f.DefValue))
				f.Changed = false
			}
		}
	}
	return platformPlanRun(t, context.Background(), args...)
}

func TestPlatformLadderEndpointsAndFormats(t *testing.T) {
	platformPlanEnv(t)
	acct, runID := "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333"
	routes := map[string]string{
		"/api/ladder/configs":       platformLadderConfigsFixture,
		"/api/ladder/runs":          platformLadderRunsFixture,
		"/api/ladder/runs/" + runID: platformLadderRunDetailFixture,
		"/api/ladder/tranches":      platformLadderTranchesFixture,
	}
	for _, tc := range []struct {
		name, want, path string
		args             []string
	}{
		{"configs json", `"cadence": "daily"`, "/api/ladder/configs?", []string{"platform-ladder", "configs", "--format", "json"}},
		{"configs table", "email_approval", "/api/ladder/configs?", []string{"platform-ladder", "configs", "--format", "table"}},
		{"runs json", `"total_hourly_commit": "2.5"`, "/api/ladder/runs?", []string{"platform-ladder", "runs", "--account-id", acct, "--provider", "aws", "--format", "json"}},
		{"run get json", `"tranches": [`, "/api/ladder/runs/" + runID + "?", []string{"platform-ladder", "run", runID, "--format", "json"}},
		{"run get table", "44444444-4444-4444-8444-444444444444", "/api/ladder/runs/" + runID + "?", []string{"platform-ladder", "run", runID, "--format", "table"}},
		{"tranches json", `"total_usd_hr": "2.5"`, "/api/ladder/tranches?", []string{"platform-ladder", "tranches", "--account-id", acct, "--provider", "aws", "--format", "json"}},
		{"tranches table", "compute-sp", "/api/ladder/tranches?", []string{"platform-ladder", "tranches", "--account-id", acct, "--provider", "aws", "--format", "table"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seen := platformLadderMock(t, func(r *http.Request) (int, string) { return 200, routes[r.URL.Path] })
			out, sinks, err := runPlatformLadder(t, tc.args...)
			require.NoError(t, err)
			assert.Empty(t, sinks)
			assert.Contains(t, out, tc.want)
			assert.NotContains(t, out, platformPlanTestKey)
			require.Len(t, *seen, 1)
			assert.True(t, strings.HasPrefix((*seen)[0], tc.path))
		})
	}
}

func TestPlatformLadderValidationPaginationAndRedaction(t *testing.T) {
	platformPlanEnv(t)
	acct := "22222222-2222-4222-8222-222222222222"
	seen := platformLadderMock(t, func(*http.Request) (int, string) {
		return 200, strings.Replace(platformLadderConfigsFixture, "daily", platformPlanTestKey, 1)
	})

	for _, args := range [][]string{
		{"platform-ladder", "configs", "--format", "xml"},
		{"platform-ladder", "runs", "--provider", "aws"},
		{"platform-ladder", "runs", "--account-id", acct, "--provider", "invalid"},
		{"platform-ladder", "runs", "--account-id", acct, "--provider", "aws", "--after-id", acct},
		{"platform-ladder", "runs", "--account-id", acct, "--provider", "aws", "--after-created-at", "0001-01-01T00:00:00Z", "--after-id", acct},
		{"platform-ladder", "run", "not-a-uuid"},
	} {
		out, sinks, err := runPlatformLadder(t, args...)
		require.Error(t, err)
		assert.Empty(t, out+sinks)
	}
	assert.Empty(t, *seen)

	out, _, err := runPlatformLadder(t, "platform-ladder", "configs", "--format", "json")
	require.ErrorContains(t, err, "withheld")
	assert.Empty(t, out)

	t.Run("multi-page runs", func(t *testing.T) {
		page := 0
		seen := platformLadderMock(t, func(*http.Request) (int, string) {
			page++
			if page == 1 {
				return 200, `{"runs":[],"next_cursor":{"created_at":"2026-11-12T00:00:00Z","id":"` + acct + `"},"total_count":2}`
			}
			return 200, platformLadderRunsFixture
		})
		out, _, err := runPlatformLadder(t, "platform-ladder", "runs", "--account-id", acct, "--provider", "aws", "--format", "json")
		require.NoError(t, err)
		assert.Contains(t, out, "33333333-3333-4333-8333-333333333333")
		assert.Len(t, *seen, 2)
		assert.Contains(t, (*seen)[1], "after_id="+acct)
	})

	t.Run("non-advancing cursor fails", func(t *testing.T) {
		platformLadderMock(t, func(*http.Request) (int, string) {
			return 200, `{"runs":[],"next_cursor":{"created_at":"2026-11-12T00:00:00Z","id":"` + acct + `"},"total_count":1}`
		})
		_, _, err := runPlatformLadder(t, "platform-ladder", "runs", "--account-id", acct, "--provider", "aws")
		require.ErrorContains(t, err, "cursor did not advance")
	})

	t.Run("pagination cap fails loud", func(t *testing.T) {
		n := 0
		platformLadderMock(t, func(*http.Request) (int, string) {
			n++
			return 200, fmt.Sprintf(`{"events":[],"next_cursor":{"created_at":"2026-11-%02dT00:00:00Z","id":"%s"},"total_usd_hr":"0","total_count":99}`, n, acct)
		})
		_, _, err := runPlatformLadder(t, "platform-ladder", "tranches", "--account-id", acct, "--provider", "aws")
		require.ErrorContains(t, err, "exceeded 20 pages")
	})
}
