package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writePatchedLadderInput(t *testing.T, mutate func(map[string]any)) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/ladder_plan_input.json")
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	mutate(doc)
	b, err := json.Marshal(doc)
	require.NoError(t, err)
	p := filepath.Join(t.TempDir(), "in.json")
	require.NoError(t, os.WriteFile(p, b, 0o600))
	return p
}

func ladderAlloc(doc map[string]any) map[string]any {
	return doc["plan_input"].(map[string]any)["result"].(map[string]any)["allocations"].([]any)[0].(map[string]any)
}

func TestLadderPlanAllocationBounds(t *testing.T) {
	cases := []struct{ name, field, value, want string }{
		{"negative gap", "gap_usd_per_hour", "-5", "gap_usd_per_hour"},
		{"zero gap", "gap_usd_per_hour", "0", "gap_usd_per_hour"},
		{"negative on-demand", "on_demand_equivalent_usd_per_hour", "-5", "on_demand_equivalent_usd_per_hour"},
		{"rate above one", "rate", "5", "rate"},
		{"zero rate", "rate", "0", "rate"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := writePatchedLadderInput(t, func(d map[string]any) { ladderAlloc(d)[tc.field] = tc.value })
			_, err := runLadderCmd(t, "plan", "--input-json", p, "--format", "json")
			require.ErrorContains(t, err, tc.want)
		})
	}
	t.Run("missing gap is rejected", func(t *testing.T) {
		p := writePatchedLadderInput(t, func(d map[string]any) { delete(ladderAlloc(d), "gap_usd_per_hour") })
		_, err := runLadderCmd(t, "plan", "--input-json", p, "--format", "json")
		require.ErrorContains(t, err, "gap_usd_per_hour")
	})
	t.Run("missing on-demand and rate stay optional", func(t *testing.T) {
		p := writePatchedLadderInput(t, func(d map[string]any) {
			delete(ladderAlloc(d), "on_demand_equivalent_usd_per_hour")
			delete(ladderAlloc(d), "rate")
		})
		_, err := runLadderCmd(t, "plan", "--input-json", p, "--format", "json")
		require.NoError(t, err)
	})
	t.Run("zero on-demand and rate one are accepted", func(t *testing.T) {
		p := writePatchedLadderInput(t, func(d map[string]any) {
			ladderAlloc(d)["on_demand_equivalent_usd_per_hour"] = "0"
			ladderAlloc(d)["rate"] = "1"
		})
		_, err := runLadderCmd(t, "plan", "--input-json", p, "--format", "json")
		require.NoError(t, err)
	})
}

func TestLadderPlanTrancheFiredAtAndLegacyStatus(t *testing.T) {
	p := writePatchedLadderInput(t, func(d map[string]any) {
		trs := d["plan_input"].(map[string]any)["tranches"].(map[string]any)["tranches"].([]any)
		trs[0].(map[string]any)["status"] = "fired"
		trs[0].(map[string]any)["fired_at"] = "2026-11-12T10:05:00Z"
		trs[1].(map[string]any)["status"] = "cancel" + "led"
	})
	out, err := runLadderCmd(t, "plan", "--input-json", p, "--format", "json")
	require.NoError(t, err)
	var doc struct {
		Tranches []map[string]any `json:"tranches"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &doc))
	byID := map[string]map[string]any{}
	for _, tr := range doc.Tranches {
		byID[tr["id"].(string)] = tr
	}
	assert.Equal(t, "2026-11-12T10:05:00Z", byID["tr-1"]["fired_at"])
	assert.Equal(t, "canceled", byID["tr-2"]["status"])

	bad := writePatchedLadderInput(t, func(d map[string]any) {
		d["plan_input"].(map[string]any)["tranches"].(map[string]any)["tranches"].([]any)[0].(map[string]any)["fired_at"] = "yesterday"
	})
	_, err = runLadderCmd(t, "plan", "--input-json", bad, "--format", "json")
	require.ErrorContains(t, err, "fired_at")
}
