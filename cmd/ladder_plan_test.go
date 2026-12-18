package main

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/ladder"
	"github.com/LeanerCloud/cloud-commitments-go/pkg/ladder/laddertest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func runLadderCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	for _, name := range []string{"format", "input-json"} {
		f := ladderPlanCmd.Flags().Lookup(name)
		require.NoError(t, f.Value.Set(f.DefValue))
		f.Changed = false
	}
	var out, errBuf bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&errBuf)
	rootCmd.SetArgs(append([]string{"ladder"}, args...))
	t.Cleanup(func() { rootCmd.SetOut(nil); rootCmd.SetErr(nil); rootCmd.SetArgs(nil) })
	err := rootCmd.Execute()
	return out.String(), err
}

func TestLadderPlanJSONParityAndTable(t *testing.T) {
	out, err := runLadderCmd(t, "plan", "--input-json", "testdata/ladder_plan_input.json", "--format", "json")
	require.NoError(t, err)
	assert.JSONEq(t, string(laddertest.PlanSummaryDTOGolden), out)

	var dto ladder.PlanSummaryDTO
	require.NoError(t, json.Unmarshal([]byte(out), &dto))
	assert.False(t, dto.IsNoOp)
	assert.Equal(t, "2.5", dto.ImmediatePurchaseUSDPerHour)

	tableOut, err := runLadderCmd(t, "plan", "--input-json", "testdata/ladder_plan_input.json", "--format", "table")
	require.NoError(t, err)
	assert.Contains(t, tableOut, "Ladder plan (aws / acct-test)")
	assert.Contains(t, tableOut, "Immediate purchase: 2.5 USD/hr")
	assert.Contains(t, tableOut, "Action purchase (compute-sp)")
}

func TestLadderPlanValidationAndCapsFailLoud(t *testing.T) {
	raw, err := os.ReadFile("testdata/ladder_plan_input.json")
	require.NoError(t, err)
	dir := t.TempDir()
	capped := filepath.Join(dir, "capped.json")
	body := bytes.ReplaceAll(raw, []byte(`"max_actions_per_run": 10`), []byte(`"max_actions_per_run": 1`))
	require.NoError(t, os.WriteFile(capped, body, 0o600))

	_, err = runLadderCmd(t, "plan", "--input-json", capped, "--format", "json")
	require.ErrorContains(t, err, "max_actions_per_run")

	_, err = runLadderCmd(t, "plan", "--input-json", dir)
	require.ErrorContains(t, err, "directory")

	_, err = runLadderCmd(t, "plan", "--input-json", capped, "--format", "xml")
	require.ErrorContains(t, err, "--format")

	_, err = runLadderCmd(t, "plan")
	require.ErrorContains(t, err, "--input-json")
}

func TestLadderPlanConfigScopeAndBaselineValidation(t *testing.T) {
	raw, err := os.ReadFile("testdata/ladder_plan_input.json")
	require.NoError(t, err)

	writePatched := func(t *testing.T, mutate func(map[string]any)) string {
		t.Helper()
		var doc map[string]any
		require.NoError(t, json.Unmarshal(raw, &doc))
		mutate(doc)
		b, mErr := json.Marshal(doc)
		require.NoError(t, mErr)
		p := filepath.Join(t.TempDir(), "in.json")
		require.NoError(t, os.WriteFile(p, b, 0o600))
		return p
	}

	t.Run("stable_usd_per_hour_by_family pass-through", func(t *testing.T) {
		p := writePatched(t, func(doc map[string]any) {
			b := doc["plan_input"].(map[string]any)["baseline"].(map[string]any)
			b["stable_usd_per_hour"] = "50"
			b["stable_usd_per_hour_by_family"] = map[string]any{"m5": "30", "c6i": "20"}
		})
		out, err := runLadderCmd(t, "plan", "--input-json", p, "--format", "json")
		require.NoError(t, err)
		var dto ladder.PlanSummaryDTO
		require.NoError(t, json.Unmarshal([]byte(out), &dto))
		assert.Equal(t, map[string]string{"m5": "30", "c6i": "20"}, dto.Baseline.StableUSDPerHourByFamily)
	})

	badCases := []struct {
		name, want string
		mutate     func(map[string]any)
	}{
		{"missing plan_input", "must include config and plan_input", func(d map[string]any) { delete(d, "plan_input") }},
		{"missing config", "must include config and plan_input", func(d map[string]any) { delete(d, "config") }},
		{"mismatched scope", "does not match", func(d map[string]any) {
			d["config"].(map[string]any)["scope"].(map[string]any)["account_id"] = "other-acct"
		}},
		{"missing mode", "mode", func(d map[string]any) { delete(d["config"].(map[string]any), "mode") }},
		{"missing cadence", "cadence", func(d map[string]any) { delete(d["config"].(map[string]any), "cadence") }},
		{"missing ramp", "ramp", func(d map[string]any) { delete(d["config"].(map[string]any), "ramp") }},
		{"zero coverage", "target_coverage_pct", func(d map[string]any) { d["config"].(map[string]any)["target_coverage_pct"] = 0 }},
		{"coverage over 100", "target_coverage_pct", func(d map[string]any) { d["config"].(map[string]any)["target_coverage_pct"] = 101 }},
		{"negative buffer", "buffer_fraction", func(d map[string]any) { d["config"].(map[string]any)["buffer_fraction"] = -0.1 }},
		{"buffer >= 1", "buffer_fraction", func(d map[string]any) { d["config"].(map[string]any)["buffer_fraction"] = 1.0 }},
		{"negative max_hourly", "max_hourly_commit_per_run", func(d map[string]any) { d["config"].(map[string]any)["max_hourly_commit_per_run"] = -1.0 }},
		{"negative target", "plan_input: target_usd_per_hour must be >= 0, got -1", func(d map[string]any) {
			d["plan_input"].(map[string]any)["target_usd_per_hour"] = "-1"
		}},
		{"old target key", `unknown field "target"`, func(d map[string]any) {
			pi := d["plan_input"].(map[string]any)
			delete(pi, "target_usd_per_hour")
			pi["target"] = "1"
		}},
		{"missing net_existing", "plan_input: result.net_existing_usd_per_hour is required", func(d map[string]any) {
			delete(d["plan_input"].(map[string]any)["result"].(map[string]any), "net_existing_usd_per_hour")
		}},
		{"negative net_existing", "net_existing_usd_per_hour", func(d map[string]any) {
			d["plan_input"].(map[string]any)["result"].(map[string]any)["net_existing_usd_per_hour"] = "-5"
		}},
		{"negative low_water", "low_water_usd_per_hour", func(d map[string]any) {
			d["plan_input"].(map[string]any)["baseline"].(map[string]any)["low_water_usd_per_hour"] = "-1"
		}},
		{"inf stable", "finite", func(d map[string]any) {
			d["plan_input"].(map[string]any)["baseline"].(map[string]any)["stable_usd_per_hour"] = "1e500"
		}},
		{"negative family", "stable_usd_per_hour_by_family", func(d map[string]any) {
			d["plan_input"].(map[string]any)["baseline"].(map[string]any)["stable_usd_per_hour_by_family"] = map[string]any{"m5": "-1"}
		}},
		{"empty family key", "empty family", func(d map[string]any) {
			d["plan_input"].(map[string]any)["baseline"].(map[string]any)["stable_usd_per_hour_by_family"] = map[string]any{"": "1"}
		}},
		{"negative percentile", "baseline.percentile", func(d map[string]any) {
			d["plan_input"].(map[string]any)["baseline"].(map[string]any)["percentile"] = -1
		}},
		{"percentile > 100", "baseline.percentile", func(d map[string]any) {
			d["plan_input"].(map[string]any)["baseline"].(map[string]any)["percentile"] = 101
		}},
		{"negative lookback", "baseline.lookback_days", func(d map[string]any) {
			d["plan_input"].(map[string]any)["baseline"].(map[string]any)["lookback_days"] = -1
		}},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			p := writePatched(t, tc.mutate)
			_, err := runLadderCmd(t, "plan", "--input-json", p, "--format", "json")
			require.ErrorContains(t, err, tc.want)
		})
	}

	t.Run("plan_input prefix is applied once", func(t *testing.T) {
		p := writePatched(t, func(d map[string]any) { d["plan_input"].(map[string]any)["target_usd_per_hour"] = "-1" })
		_, err := runLadderCmd(t, "plan", "--input-json", p, "--format", "json")
		require.EqualError(t, err, "plan_input: target_usd_per_hour must be >= 0, got -1")
	})

	t.Run("non-finite config floats fail validation", func(t *testing.T) {
		for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
			cfg := &ladder.LadderConfig{
				Scope: ladder.Scope{Provider: "aws", AccountID: "acct-test"},
				Mode:  ladder.ModeEmailApproval, Cadence: ladder.CadenceDaily,
				Ramp:              ladder.RampSchedule{Steps: []ladder.RampStep{{AfterDays: 0, Fraction: 1}}},
				TargetCoveragePct: 100, BufferFraction: 0.1, BaselinePercentile: 5, LookbackDays: 30,
				MaxActionsPerRun: 1, BufferUtilizationThresholdPct: 90, MaxHourlyCommitPerRun: &bad,
			}
			require.Error(t, cfg.Validate())
		}
	})
}

func TestLadderPlanInputFileGaps(t *testing.T) {
	raw, err := os.ReadFile("testdata/ladder_plan_input.json")
	require.NoError(t, err)
	write := func(t *testing.T, body []byte) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "in.json")
		require.NoError(t, os.WriteFile(p, body, 0o600))
		return p
	}
	padTo := func(n int) []byte {
		body := bytes.TrimRight(raw, " \n\t")
		require.LessOrEqual(t, len(body), n)
		return append(append([]byte{}, body...), bytes.Repeat([]byte(" "), n-len(body))...)
	}

	t.Run("trailing data after the document is rejected", func(t *testing.T) {
		for name, tail := range map[string]string{"second document": `{}`, "garbage": `x`} {
			t.Run(name, func(t *testing.T) {
				body := append(append([]byte{}, bytes.TrimRight(raw, "\n")...), []byte("\n"+tail)...)
				_, err := runLadderCmd(t, "plan", "--input-json", write(t, body), "--format", "json")
				require.EqualError(t, err, "invalid --input-json: unexpected trailing data")
			})
		}
	})

	t.Run("file of exactly 1 MiB is read", func(t *testing.T) {
		out, err := runLadderCmd(t, "plan", "--input-json", write(t, padTo(1<<20)), "--format", "json")
		require.NoError(t, err)
		assert.JSONEq(t, string(laddertest.PlanSummaryDTOGolden), out)
	})

	t.Run("file of 1 MiB plus one byte is rejected", func(t *testing.T) {
		_, err := runLadderCmd(t, "plan", "--input-json", write(t, padTo(1<<20+1)), "--format", "json")
		require.EqualError(t, err, "--input-json could not be read within the 1 MiB limit")
	})

	t.Run("directory is rejected", func(t *testing.T) {
		_, err := runLadderCmd(t, "plan", "--input-json", t.TempDir())
		require.EqualError(t, err, "--input-json must be a file, not a directory")
	})
}

func TestLadderPlanReportsPlanInputBeforeConfigError(t *testing.T) {
	raw, err := os.ReadFile("testdata/ladder_plan_input.json")
	require.NoError(t, err)
	run := func(t *testing.T, badPlanInput, badConfig bool) error {
		t.Helper()
		var doc map[string]any
		require.NoError(t, json.Unmarshal(raw, &doc))
		if badPlanInput {
			doc["plan_input"].(map[string]any)["target_usd_per_hour"] = "-1"
		}
		if badConfig {
			delete(doc["config"].(map[string]any), "mode")
		}
		body, mErr := json.Marshal(doc)
		require.NoError(t, mErr)
		p := filepath.Join(t.TempDir(), "in.json")
		require.NoError(t, os.WriteFile(p, body, 0o600))
		_, rErr := runLadderCmd(t, "plan", "--input-json", p, "--format", "json")
		return rErr
	}

	require.EqualError(t, run(t, true, true), "plan_input: target_usd_per_hour must be >= 0, got -1")
	require.EqualError(t, run(t, true, false), "plan_input: target_usd_per_hour must be >= 0, got -1")
	require.EqualError(t, run(t, false, true), "config: mode: unknown ladder mode \"\"")
}
