package main

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/insurance"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func catalogFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	require.NoError(t, err)
	return string(b)
}

func catalogHandler(t *testing.T, skusBody, cmpBody string, failPath string, failStatus int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if failPath != "" && strings.HasSuffix(r.URL.Path, failPath) {
			if failStatus == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "9")
			}
			http.Error(w, quoteVendor+" "+archeraTestKey, failStatus)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/catalog/skus") {
			w.Header().Set("X-Pagination", `{"total":1,"total_pages":1,"page":1,"first_page":1,"last_page":1}`)
			_, _ = w.Write([]byte(skusBody))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/catalog/skus/offer-comparison") {
			_, _ = w.Write([]byte(cmpBody))
			return
		}
		t.Errorf("unexpected catalog path %s", r.URL.Path)
	}
}

func catalogArgs() []string {
	return []string{
		"--instance-type", "m5.large", "--region", "us-east-1", "--platform", "Linux/UNIX",
		"--tenancy", "default", "--term", "1yr", "--payment-option", "no_upfront", "--count", "2",
	}
}

func catalogEnv() map[string]string {
	return map[string]string{archeraEnvAPIKey: archeraTestKey, archeraEnvOrgID: archeraTestOrg}
}

func runCatalogQuote(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	return runArcheraCommand(t, "archera-catalog-quote", catalogEnv(), args...)
}

func TestArcheraCatalogQuoteJSONAndTableParity(t *testing.T) {
	skus := catalogFixture(t, "archera_catalog_skus_ec2.json")
	cmp := catalogFixture(t, "archera_catalog_offer_comparison_ec2.json")
	for _, format := range []string{"json", "table"} {
		t.Run(format, func(t *testing.T) {
			rec := setupArchera(t, catalogHandler(t, skus, cmp, "", 0))
			out, errOut, err := runCatalogQuote(t, append(catalogArgs(), "--format", format)...)
			require.NoError(t, err)
			assert.Empty(t, errOut)
			require.Len(t, rec.requests, 2)
			assert.Equal(t, "/beta/v1/org/"+archeraTestOrg+"/catalog/skus", rec.requests[0].URL.Path)
			assert.Equal(t, "/beta/v1/org/"+archeraTestOrg+"/catalog/skus/offer-comparison", rec.requests[1].URL.Path)
			assert.Equal(t, "2", rec.requests[1].URL.Query().Get("quantity"))
			assert.NotContains(t, out, archeraTestKey)
			if format == "json" {
				var got archeraCatalogQuoteOutput
				require.NoError(t, json.Unmarshal([]byte(out), &got))
				assert.Equal(t, "quote", got.Status)
				require.NotNil(t, got.Quote)
				assert.Equal(t, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", got.Quote.SKUID)
				assert.Equal(t, int64(2), got.Quote.Quantity)
				assert.True(t, got.Quote.PremiumIncluded)
				assert.True(t, got.Quote.HasGuaranteed)
				assert.Nil(t, got.Quote.Currency)
				require.Len(t, got.Quote.Guaranteed, 1)
				require.Len(t, got.Quote.Native, 1)
				assert.Equal(t, "91.104", *got.Quote.Guaranteed[0].Monthly.CommitmentCostTotal)
				assert.Equal(t, "6.104", *got.Quote.Guaranteed[0].Monthly.Premium)
				assert.Equal(t, "49.056", *got.Quote.Guaranteed[0].Monthly.NetSavings)
				assert.Equal(t, "140.16", *got.Quote.OnDemandBaselineCost)
				require.Len(t, got.Quote.Targets, 1)
				assert.Equal(t, insurance.TermReasonExactMatch, got.Quote.Targets[0].ActualTermReason)
			} else {
				assert.Contains(t, out, "Archera Beta catalog quote (read-only)")
				assert.Contains(t, out, "Guaranteed candidate bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
				assert.Contains(t, out, "Native candidate dddddddd-dddd-4ddd-8ddd-dddddddddddd")
				assert.Contains(t, out, "91.104")
			}
		})
	}
}
