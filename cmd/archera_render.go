package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"reflect"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/insurance"
)

const (
	archeraMonthlyBasis = "730-hour monthly rate"
	archeraUpfrontBasis = "one-time"
	archeraPlanWideNote = "This comparison covers the whole Archera plan. It is not mapped onto CUDly recommendation rows or recommendation CSV output."
	archeraCaveat       = "A plan comparison is a hypothetical rollup, never a bindable insurance quote, and never a purchase. " +
		"An insured target of 100% is a requested target subject to Archera underwriting allowances, not a guarantee. " +
		"The API exposes no per-line product support or allowance verdict, so product support and allowance are shown as unknown unless Archera's documentation says otherwise."
	archeraMaxFieldSize = 256
	archeraMaxErrorSize = 512
)

// archeraSanitize strips control characters (ESC, C1 and the rest of
// unicode.IsControl), format characters (bidi overrides, zero-width) and line
// or paragraph separators from a vendor string and caps it at
// archeraMaxFieldSize bytes on a rune boundary, so it is safe to print to a
// terminal.
func archeraSanitize(s string) string { return archeraSanitizeN(s, archeraMaxFieldSize) }

func archeraSanitizeN(s string, maxBytes int) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > maxBytes {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

func archeraSanitizePtr(s *string) *string {
	if s == nil {
		return nil
	}
	v := archeraSanitize(*s)
	return &v
}

// archeraMoney renders an exact decimal via insurance.Decimal and fails loud
// with insurance.ErrUnrepresentable when r has no finite decimal form. nil is
// unknown and returns nil so JSON gets null.
func archeraMoney(r *big.Rat) (*string, error) {
	return insurance.Decimal(r)
}

func buildArcheraDTO(c *insurance.Comparison, plan *insurance.Plan) (*insurance.ComparisonDTO, error) {
	return insurance.BuildComparisonWithPlan(c, plan)
}

func archeraMaskComparisonStrings(v reflect.Value, key string) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			archeraMaskComparisonStrings(v.Elem(), key)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			archeraMaskComparisonStrings(v.Field(i), key)
		}
	case reflect.Slice:
		for i := range v.Len() {
			archeraMaskComparisonStrings(v.Index(i), key)
		}
	case reflect.String:
		s := strings.ReplaceAll(v.String(), key, "[redacted]")
		if archeraKeyReadable(s, key) {
			s = archeraWithheld
		}
		v.SetString(s)
	}
}

func renderArcheraComparison(dto *insurance.ComparisonDTO, format, key string) ([]byte, error) {
	if dto == nil {
		return nil, errors.New("comparison output is unavailable")
	}
	archeraMaskComparisonStrings(reflect.ValueOf(dto).Elem(), key)
	var jsonBuf bytes.Buffer
	if err := renderArcheraJSON(&jsonBuf, dto); err != nil {
		return nil, err
	}
	if archeraJSONHasKey(jsonBuf.Bytes(), key) {
		return nil, errors.New("comparison output cannot be safely displayed")
	}
	if format == "json" {
		return jsonBuf.Bytes(), nil
	}
	var tableBuf bytes.Buffer
	if err := renderArcheraTable(&tableBuf, dto); err != nil {
		return nil, err
	}
	if strings.Contains(archeraSkeleton(tableBuf.String()), archeraSkeleton(key)) {
		return nil, errors.New("comparison output cannot be safely displayed")
	}
	return tableBuf.Bytes(), nil
}

func renderArcheraJSON(w io.Writer, dto *insurance.ComparisonDTO) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(dto)
}

func archeraStr(s *string) string {
	if s == nil {
		return "unknown"
	}
	return *s
}

func archeraCalculatingStr(b *bool) string {
	if b == nil {
		return "unknown"
	}
	if *b {
		return "true"
	}
	return "false"
}

func archeraTotalsLine(m insurance.FinancialsDTO, upfront *string) string {
	return fmt.Sprintf("commitment cost %s, cloud provider cost %s, premium %s, gross savings %s, net savings %s, covered on-demand %s (%s); upfront %s (%s)",
		archeraStr(m.CommitmentCostTotal), archeraStr(m.CloudProviderCost), archeraStr(m.Premium), archeraStr(m.GrossSavings),
		archeraStr(m.NetSavings), archeraStr(m.CoveredOnDemandCost), archeraMonthlyBasis, archeraStr(upfront), archeraUpfrontBasis)
}

func renderArcheraTable(w io.Writer, d *insurance.ComparisonDTO) error {
	var b strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	p("%s", d.Title)
	p("Plan: %s   Fetched: %s   Calculating: %s", d.PlanID, d.FetchedAt, archeraCalculatingStr(d.IsCalculating))
	p("%s", d.CurrencyNote)
	p("%s", d.BasisNote)
	p("%s", d.DeltaBasisNote)
	p("%s", archeraPlanWideNote)
	p("%s", archeraCaveat)
	p("")
	p("Current totals: %s", archeraTotalsLine(d.Current.FinancialsDTO, d.Current.UpfrontCost))
	for i := range d.Hypotheticals {
		h := &d.Hypotheticals[i]
		p("")
		p("Hypothetical %d: term %s, payment %s", i+1, archeraStr(h.ContractTerm), h.PaymentOption)
		p("  totals: %s", archeraTotalsLine(h.Totals.FinancialsDTO, h.Totals.UpfrontCost))
		p("  delta vs current: monthly net savings %s, monthly commitment cost %s, upfront %s",
			archeraStr(h.DeltaVsCurrent.MonthlyNetSavings), archeraStr(h.DeltaVsCurrent.MonthlyCommitmentCost), archeraStr(h.DeltaVsCurrent.UpfrontCost))
		for _, li := range h.LineItems {
			p("  line item %s: term %s, payment %s, type %s, reason %s", li.LineItemID, archeraStr(li.ActualTerm),
				archeraStr(li.ActualPaymentOption), archeraStr(li.ActualCommitmentType), li.Reason)
		}
	}
	for i := range d.Rows {
		r := &d.Rows[i]
		p("")
		p("Line item %s", r.LineItemID)
		writeArcheraOffer(p, "current", r.Current)
		for j := range r.Candidates {
			writeArcheraOffer(p, "candidate", r.Candidates[j])
		}
	}
	p("")
	p("%s", d.NonGatingDisclosure)
	p("%s", d.SponsorshipDisclosure)
	_, err := io.WriteString(w, b.String())
	return err
}

func writeArcheraOffer(p func(string, ...any), kind string, o insurance.OfferDTO) {
	lease := ""
	if o.LeaseAttached {
		lease = ", lease attached"
	}
	p("  %s offer %s: %s %s, region %s, term %s, payment %s%s", kind, o.OfferID, o.Provider, o.CommitmentType,
		archeraStr(o.Region), archeraStr(o.ContractTerm), archeraStr(o.PaymentOption), lease)
	if o.ArcheraOfferName != nil {
		p("    Archera offer name: %s", *o.ArcheraOfferName)
	}
	p("    discount rate %s (0-1 basis), breakeven days %s", archeraStr(o.DiscountRate), archeraStr(o.BreakevenDays))
	p("    %s", archeraTotalsLine(o.Monthly, o.UpfrontCost))
	p("    delta vs current: monthly net savings %s, upfront %s, discount rate %s, breakeven days %s",
		archeraStr(o.DeltaVsCurrent.MonthlyNetSavings), archeraStr(o.DeltaVsCurrent.UpfrontCost),
		archeraStr(o.DeltaVsCurrent.DiscountRate), archeraStr(o.DeltaVsCurrent.BreakevenDays))
	if o.ProductSupport.Status == string(insurance.ProductSupportSupported) {
		p("    Archera product support: supported (underwriting allowance: %s, customer eligibility: %s; %s; %s)",
			o.ProductSupport.UnderwritingAllowed, o.ProductSupport.CustomerEligibility, o.ProductSupport.Source, o.ProductSupport.Evidence)
	} else {
		p("    Archera product support: unknown (underwriting allowance: %s, customer eligibility: %s)",
			o.ProductSupport.UnderwritingAllowed, o.ProductSupport.CustomerEligibility)
	}
}
