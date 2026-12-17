package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/ladder"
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
	want, err := os.ReadFile("testdata/ladder_plan_summary.golden.json")
	require.NoError(t, err)
	assert.JSONEq(t, string(want), out)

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
