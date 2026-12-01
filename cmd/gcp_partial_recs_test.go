package main

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	gcpprovider "github.com/LeanerCloud/cloud-commitments-go/providers/gcp"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// fakeGCPPartial satisfies gcp.PartialResult without the provider's internals.
type fakeGCPPartial struct {
	failed  []string
	skipped int
}

func (e *fakeGCPPartial) Error() string           { return "partial" }
func (e *fakeGCPPartial) Partial() bool           { return true }
func (e *fakeGCPPartial) FailedRegions() []string { return e.failed }
func (e *fakeGCPPartial) SkippedCount() int       { return e.skipped }
func (e *fakeGCPPartial) SkipReasons() []string   { return nil }

func TestFetchRecommendationsForRegionGCPPartial(t *testing.T) {
	recs := []common.Recommendation{{Service: common.ServiceCompute, Region: "us-central1", Count: 1}}
	canceled := func() context.Context {
		c, cancel := context.WithCancel(context.Background())
		cancel()
		return c
	}
	cases := []struct {
		name    string
		failed  []string
		skipped int
		ctx     func() context.Context
		wantErr bool
		warns   []string
	}{
		{"partial keeps recs and warns", []string{"europe-west1", "asia-east1"}, 0, context.Background, false,
			[]string{"Incomplete: GCP recommendations", "europe-west1", "asia-east1"}},
		{"partial wins over a canceled ctx", []string{"europe-west1"}, 0, canceled, false, []string{"europe-west1"}},
		{"failed regions and skipped recs warn about both", []string{"europe-west1"}, 3, context.Background, false,
			[]string{"europe-west1", "3 recommendation(s) were also skipped"}},
		{"skips-only partial is not a region gap", nil, 2, context.Background, true, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			prev := AppLogger.Writer()
			AppLogger.SetOutput(&out)
			t.Cleanup(func() { AppLogger.SetOutput(prev) })
			client := &MockRecommendationsClient{}
			client.On("GetRecommendations", mock.Anything, mock.Anything).Return(recs, &fakeGCPPartial{failed: tc.failed, skipped: tc.skipped})
			got, err := fetchRecommendationsForRegion(tc.ctx(), client, common.ServiceCompute, "us-central1", Config{TermYears: 1})
			if tc.wantErr {
				require.ErrorIs(t, err, errRecommendationFetch)
				require.Nil(t, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, recs, got)
			for _, w := range tc.warns {
				require.Contains(t, out.String(), w)
			}
		})
	}
}

func TestFetchRecommendationsForRegionGCPPermissionDenied(t *testing.T) {
	denied := &gcpprovider.PermissionDeniedError{}
	client := &MockRecommendationsClient{}
	client.On("GetRecommendations", mock.Anything, mock.Anything).Return(nil, denied)
	got, err := fetchRecommendationsForRegion(context.Background(), client, common.ServiceCompute, "us-central1", Config{TermYears: 1})
	require.Nil(t, got)
	require.ErrorIs(t, err, errRecommendationFetch)
	var typed *gcpprovider.PermissionDeniedError
	require.True(t, errors.As(err, &typed))
}
