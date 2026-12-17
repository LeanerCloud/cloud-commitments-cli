package main

import (
	"encoding/json"
	"net/http"
	"os"
	"strconv"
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
			total := strings.Count(skusBody, `"instance_type"`)
			w.Header().Set("X-Pagination", `{"total":`+strconv.Itoa(total)+`,"total_pages":1,"page":1,"first_page":1,"last_page":1}`)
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

func catalogArgsWith(overrides ...string) []string {
	args := map[string]string{
		"instance-type": "m5.large", "region": "us-east-1", "platform": "Linux/UNIX",
		"tenancy": "default", "term": "1yr", "payment-option": "no_upfront", "count": "2",
	}
	for i := 0; i+1 < len(overrides); i += 2 {
		args[overrides[i]] = overrides[i+1]
	}
	out := make([]string, 0, 2*len(args))
	for k, v := range args {
		out = append(out, "--"+k, v)
	}
	return out
}

func TestArcheraCatalogQuoteDefaultOffAndInvalidInputs(t *testing.T) {
	rec := setupArchera(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected HTTP call") })
	_, _, err := runCatalogQuote(t, "--help")
	require.NoError(t, err)
	assert.Empty(t, rec.requests)

	usages := strings.ToLower(archeraCatalogQuoteCmd.Flags().FlagUsages())
	for _, bad := range []string{"key", "token", "secret", "password"} {
		assert.NotContains(t, usages, bad)
	}

	_, _, err = runArcheraCommand(t, "archera-catalog-quote", map[string]string{archeraEnvOrgID: archeraTestOrg}, catalogArgs()...)
	require.ErrorContains(t, err, archeraEnvAPIKey)

	for _, args := range [][]string{
		catalogArgsWith("instance-type", ""),
		catalogArgsWith("region", "us-east-1\x1b[31m"),
		catalogArgsWith("platform", ""),
		catalogArgsWith("tenancy", ""),
		catalogArgsWith("term", "2yr"),
		catalogArgsWith("payment-option", "No Upfront"),
		catalogArgsWith("count", "0"),
		catalogArgsWith("count", "10001"),
		append(catalogArgs(), "--format", "xml"),
	} {
		out, errOut, err := runCatalogQuote(t, args...)
		require.Error(t, err)
		assert.Empty(t, out)
		assert.NotContains(t, errOut+err.Error(), archeraTestKey)
	}
	assert.Empty(t, rec.requests)
}

func TestArcheraCatalogQuoteStatusesFallbackAndErrors(t *testing.T) {
	skus := catalogFixture(t, "archera_catalog_skus_ec2.json")
	fallbackCmp := catalogFixture(t, "archera_catalog_offer_comparison_fallback.json")

	t.Run("fallback_closest_shorter", func(t *testing.T) {
		setupArchera(t, catalogHandler(t, skus, fallbackCmp, "", 0))
		out, _, err := runCatalogQuote(t, append(catalogArgsWith("term", "3yr", "count", "1"), "--format", "json")...)
		require.NoError(t, err)
		var got archeraCatalogQuoteOutput
		require.NoError(t, json.Unmarshal([]byte(out), &got))
		assert.Equal(t, "quote", got.Status)
		require.NotNil(t, got.Quote)
		assert.Equal(t, insurance.TermReasonFallbackShorter, got.Quote.Targets[0].ActualTermReason)
	})

	t.Run("0 SKUs -> unavailable", func(t *testing.T) {
		rec := setupArchera(t, catalogHandler(t, "[]", "", "", 0))
		out, _, err := runCatalogQuote(t, append(catalogArgs(), "--format", "json")...)
		require.NoError(t, err)
		assert.Len(t, rec.requests, 1)
		assert.Contains(t, out, `"status": "unavailable"`)
		assert.Contains(t, out, `"quote": null`)
	})

	t.Run("2 SKUs -> ambiguous", func(t *testing.T) {
		two := "[" + strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(skus), "["), "]") + "," +
			strings.Replace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(skus), "["), "]"),
				"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", 1) + "]"
		rec := setupArchera(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Pagination", `{"total":2,"total_pages":1,"page":1,"first_page":1,"last_page":1}`)
			_, _ = w.Write([]byte(two))
		})
		out, _, err := runCatalogQuote(t, append(catalogArgs(), "--format", "json")...)
		require.NoError(t, err)
		assert.Len(t, rec.requests, 1)
		assert.Contains(t, out, `"status": "ambiguous"`)
		assert.Contains(t, out, `"ambiguous_catalog_skus"`)
	})

	t.Run("pricing_error -> unavailable with pricing_status", func(t *testing.T) {
		errCmp := strings.Replace(catalogFixture(t, "archera_catalog_offer_comparison_errors.json"),
			"22222222-2222-4222-8222-222222222222", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", 1)
		setupArchera(t, catalogHandler(t, skus, errCmp, "", 0))
		out, _, err := runCatalogQuote(t, append(catalogArgsWith("count", "1"), "--format", "json")...)
		require.NoError(t, err)
		assert.Contains(t, out, `"status": "unavailable"`)
		assert.Contains(t, out, `"pricing_status": "pricing_error"`)
	})

	t.Run("vendor 429 fixed error", func(t *testing.T) {
		setupArchera(t, catalogHandler(t, skus, "", "/catalog/skus", http.StatusTooManyRequests))
		out, errOut, err := runCatalogQuote(t, catalogArgs()...)
		require.Error(t, err)
		assert.Empty(t, out)
		assert.Contains(t, err.Error(), "archera catalog quote failed: vendor_rejected at catalog_skus (HTTP 429) (retry after 9s; not retried automatically)")
		assert.NotContains(t, out+errOut+err.Error(), quoteVendor)
		assert.NotContains(t, out+errOut+err.Error(), archeraTestKey)
	})
}

func TestArcheraCatalogQuoteSkeletonGuardAndRedaction(t *testing.T) {
	skus := catalogFixture(t, "archera_catalog_skus_ec2.json")
	cmp := catalogFixture(t, "archera_catalog_offer_comparison_ec2.json")
	for _, key := range []string{archeraTestKey, "abcd<efgh", "Ab&Cd>Ef12"} {
		for _, format := range []string{"json", "table"} {
			t.Run(format+"/"+key, func(t *testing.T) {
				maskedCmp := strings.ReplaceAll(cmp, "Guaranteed 1Y RI", "x"+key+"y")
				setupArchera(t, catalogHandler(t, skus, maskedCmp, "", 0))
				env := catalogEnv()
				env[archeraEnvAPIKey] = key
				out, errOut, err := runArcheraCommand(t, "archera-catalog-quote", env, append(catalogArgs(), "--format", format)...)
				require.NoError(t, err)
				assert.Contains(t, out, "[redacted]")
				assertQuoteHasNoKey(t, out+errOut, key)
			})
		}
	}
	res := archeraCatalogQuoteResult(&insurance.CatalogRecommendationQuote{
		Status:        insurance.QuoteStatusUnavailable,
		Reason:        insurance.Reason("bad " + archeraTestKey),
		PricingStatus: insurance.CatalogPricingStatus("status " + archeraTestKey),
	}, archeraTestKey)
	assert.Equal(t, "bad [redacted]", res.Reason)
	assert.Equal(t, "status [redacted]", res.PricingStatus)

	_, err := archeraCatalogQuoteRender(&archeraCatalogQuoteOutput{Status: "unavailable"}, "json", `"status": "unavailable"`)
	require.Error(t, err)
}
