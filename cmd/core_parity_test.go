package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/insurance/insurancetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// normalizeParityFetchedAt requires the document's fetched_at to be an RFC3339
// UTC instant close to now, then overwrites it with want so the wall-clock
// value does not break the comparison with the core golden.
func normalizeParityFetchedAt(t *testing.T, doc map[string]any, want string) {
	t.Helper()
	got, ok := doc["fetched_at"].(string)
	require.True(t, ok, "fetched_at must be a string")
	assert.Regexp(t, `^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$`, got)
	parsed, err := time.Parse(time.RFC3339, got)
	require.NoError(t, err)
	_, offset := parsed.Zone()
	require.Zero(t, offset, "fetched_at must be UTC")
	assertArcheraFetchedUTC(t, got)
	doc["fetched_at"] = want
}

func parityDoc(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	return doc
}

// assertCoreParity compares a consumer DTO with the core golden after both
// sides share the golden's fixed fetched_at.
func assertCoreParity(t *testing.T, got map[string]any, golden []byte) {
	t.Helper()
	want := parityDoc(t, golden)
	wantFetched, ok := want["fetched_at"].(string)
	require.True(t, ok, "golden fetched_at must be a string")
	normalizeParityFetchedAt(t, got, wantFetched)
	gotJSON, err := json.Marshal(got)
	require.NoError(t, err)
	assert.JSONEq(t, string(golden), string(gotJSON))
}

func TestArcheraComparisonMatchesCoreGolden(t *testing.T) {
	setupArchera(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/comparison") {
			_, _ = w.Write(insurancetest.ComparisonWire)
			return
		}
		_, _ = w.Write(insurancetest.PlanWire)
	})
	out, errOut, err := runArchera(t, fullEnv(), "--format", "json")
	require.NoError(t, err)
	assert.Empty(t, errOut)
	assertCoreParity(t, parityDoc(t, []byte(out)), insurancetest.ComparisonWithPlanGolden)
}
