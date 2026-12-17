package main

import (
	"testing"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/LeanerCloud/cloud-commitments-go/pkg/insurance/insurancetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestArcheraCatalogQuoteMatchesCoreGolden(t *testing.T) {
	setupArchera(t, catalogHandler(t, string(insurancetest.CatalogSKUsEC2), string(insurancetest.CatalogOfferComparisonEC2), "", 0))
	out, errOut, err := runCatalogQuote(t, append(catalogArgs(), "--format", "json")...)
	require.NoError(t, err)
	assert.Empty(t, errOut)
	envelope := parityDoc(t, []byte(out))

	assert.Equal(t, "quote", envelope["status"])
	assert.Equal(t, archeraCatalogNote, envelope["note"])
	assert.Equal(t, common.ArcheraNonGatingDisclosure, envelope["non_gating_disclosure"])
	assert.Equal(t, common.ArcheraSponsorshipDisclosure, envelope["sponsorship_disclosure"])

	quote, ok := envelope["quote"].(map[string]any)
	require.True(t, ok, "quote subtree must be an object")
	assertCoreParity(t, quote, insurancetest.CatalogQuoteGolden)
}
