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

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/LeanerCloud/cloud-commitments-go/pkg/insurance"
)

const (
	archeraTitle        = "Archera commitment plan comparison (read-only)"
	archeraMonthlyBasis = "730-hour monthly rate"
	archeraUpfrontBasis = "one-time"
	archeraPlanWideNote = "This comparison covers the whole Archera plan. It is not mapped onto CUDly recommendation rows or recommendation CSV output."
	archeraCaveat       = "A plan comparison is a hypothetical rollup, never a bindable insurance quote, and never a purchase. " +
		"An insured target of 100% is a requested target subject to Archera underwriting allowances, not a guarantee. " +
		"The API exposes no per-line product support or allowance verdict, so product support and allowance are shown as unknown unless Archera's documentation says otherwise."
	archeraPremiumNote  = "Totals include the Archera premium. The API reports no currency, so amounts are unlabelled."
	archeraMaxFieldSize = 256
	archeraMaxErrorSize = 512
	archeraCurrencyNote = "currency not provided by Archera"
	archeraBasisNote    = "Monthly figures are 730-hour monthly rates; the Archera premium is already included in commitment cost totals; upfront figures are one-time amounts and are never summed with monthly rates."
	archeraDeltaNote    = "Hypothetical deltas compare against the current plan, not against on-demand."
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

type archeraMoneyMapper struct{ err error }

func (m *archeraMoneyMapper) dec(r *big.Rat) *string {
	s, err := archeraMoney(r)
	if err != nil && m.err == nil {
		m.err = err
	}
	return s
}

type archeraFinancialsDTO struct {
	CommitmentCostTotal *string `json:"commitment_cost_total"`
	CloudProviderCost   *string `json:"cloud_provider_cost"`
	Premium             *string `json:"premium"`
	GrossSavings        *string `json:"gross_savings"`
	NetSavings          *string `json:"net_savings"`
	CoveredOnDemandCost *string `json:"covered_on_demand_cost"`
}

type archeraTotalsDTO struct {
	Monthly     archeraFinancialsDTO `json:"monthly_rate_730h"`
	UpfrontCost *string              `json:"upfront_cost_one_time"`
}

type archeraLineItemDTO struct {
	LineItemID           string  `json:"line_item_id"`
	ActualTerm           *string `json:"actual_term"`
	ActualPaymentOption  *string `json:"actual_payment_option"`
	ActualCommitmentType *string `json:"actual_commitment_type"`
	Reason               string  `json:"reason"`
}

type archeraHypotheticalDTO struct {
	ContractTerm               *string              `json:"contract_term"`
	PaymentOption              string               `json:"payment_option"`
	Totals                     archeraTotalsDTO     `json:"totals"`
	DeltaMonthlyNetSavings     *string              `json:"delta_monthly_net_savings"`
	DeltaMonthlyCommitmentCost *string              `json:"delta_monthly_commitment_cost"`
	DeltaUpfrontCost           *string              `json:"delta_upfront_cost"`
	LineItems                  []archeraLineItemDTO `json:"line_items"`
}

type archeraProductSupportDTO struct {
	Status   string `json:"status"`
	Source   string `json:"source,omitempty"`
	Evidence string `json:"evidence,omitempty"`
}

type archeraDeltaDTO struct {
	MonthlyNetSavings *string `json:"monthly_net_savings"`
	UpfrontCost       *string `json:"upfront_cost"`
	DiscountRate      *string `json:"discount_rate"`
	BreakevenDays     *string `json:"breakeven_days"`
}

type archeraOfferDTO struct { //nolint:govet // fieldalignment: field order is the JSON output contract (testdata/archera_json.golden)
	IsCurrent             bool                     `json:"is_current"`
	OfferID               string                   `json:"offer_id"`
	CommitmentType        string                   `json:"commitment_type"`
	Provider              string                   `json:"provider"`
	Region                *string                  `json:"region"`
	ContractTerm          *string                  `json:"contract_term"`
	PaymentOption         *string                  `json:"payment_option"`
	LeaseAttached         bool                     `json:"lease_attached"`
	ArcheraOfferName      *string                  `json:"archera_offer_name"`
	DiscountRate          *string                  `json:"discount_rate"`
	BreakevenDays         *string                  `json:"breakeven_days"`
	Totals                archeraTotalsDTO         `json:"totals"`
	DeltaVsCurrent        archeraDeltaDTO          `json:"delta_vs_current"`
	ArcheraProductSupport archeraProductSupportDTO `json:"archera_product_support"`
}

type archeraRowDTO struct {
	LineItemID string            `json:"line_item_id"`
	Current    archeraOfferDTO   `json:"current"`
	Candidates []archeraOfferDTO `json:"candidates"`
}

// archeraComparisonDTO is the CLI's stable JSON contract. Money values are
// exact decimal strings; null means unknown, never zero.
type archeraComparisonDTO struct { //nolint:govet // fieldalignment: field order is the JSON output contract (testdata/archera_json.golden)
	Title                 string                   `json:"title"`
	PlanID                string                   `json:"plan_id"`
	FetchedAt             string                   `json:"fetched_at"`
	Currency              *string                  `json:"currency"`
	IsCalculating         *bool                    `json:"is_calculating,omitempty"`
	PremiumIncluded       bool                     `json:"premium_included"`
	MonthlyBasis          string                   `json:"monthly_basis"`
	UpfrontBasis          string                   `json:"upfront_basis"`
	PlanWide              string                   `json:"plan_wide_note"`
	Caveat                string                   `json:"caveat"`
	Current               archeraTotalsDTO         `json:"current_totals"`
	Hypotheticals         []archeraHypotheticalDTO `json:"hypothetical_totals"`
	Rows                  []archeraRowDTO          `json:"rows"`
	NonGatingDisclosure   string                   `json:"non_gating_disclosure"`
	SponsorshipDisclosure string                   `json:"sponsorship_disclosure"`
}

func (m *archeraMoneyMapper) financials(f insurance.Financials) archeraFinancialsDTO {
	return archeraFinancialsDTO{
		CommitmentCostTotal: m.dec(f.CommitmentCostTotal),
		CloudProviderCost:   m.dec(f.CloudProviderCost),
		Premium:             m.dec(f.Premium),
		GrossSavings:        m.dec(f.GrossSavings),
		NetSavings:          m.dec(f.NetSavings),
		CoveredOnDemandCost: m.dec(f.CoveredOnDemandCost),
	}
}

func (m *archeraMoneyMapper) totals(t insurance.Totals) archeraTotalsDTO {
	return archeraTotalsDTO{Monthly: m.financials(t.Monthly), UpfrontCost: m.dec(t.UpfrontCost)}
}

func archeraPayment(p *insurance.PaymentOption) *string {
	if p == nil {
		return nil
	}
	s := archeraSanitize(string(*p))
	return &s
}

func (m *archeraMoneyMapper) offer(e insurance.OfferEntry) archeraOfferDTO {
	support := insurance.AssessProductSupport(e.Provider, e.CommitmentType)
	ps := archeraProductSupportDTO{Status: string(support.Status)}
	if support.Status == insurance.ProductSupportSupported {
		ps.Source, ps.Evidence = support.Source, support.Evidence
	}
	return archeraOfferDTO{
		IsCurrent:        e.IsCurrent,
		OfferID:          archeraSanitize(e.OfferID),
		CommitmentType:   archeraSanitize(e.CommitmentType),
		Provider:         archeraSanitize(string(e.Provider)),
		Region:           archeraSanitizePtr(e.Region),
		ContractTerm:     archeraSanitizePtr(e.ContractTerm),
		PaymentOption:    archeraPayment(e.PaymentOption),
		LeaseAttached:    e.LeaseBacked(),
		ArcheraOfferName: archeraSanitizePtr(e.GuaranteedDisplayName),
		DiscountRate:     m.dec(e.DiscountRate),
		BreakevenDays:    m.dec(e.BreakevenDays),
		Totals:           archeraTotalsDTO{Monthly: m.financials(e.Monthly), UpfrontCost: m.dec(e.UpfrontCost)},
		DeltaVsCurrent: archeraDeltaDTO{
			MonthlyNetSavings: m.dec(e.Delta.MonthlyNetSavings),
			UpfrontCost:       m.dec(e.Delta.UpfrontCost),
			DiscountRate:      m.dec(e.Delta.DiscountRate),
			BreakevenDays:     m.dec(e.Delta.BreakevenDays),
		},
		ArcheraProductSupport: ps,
	}
}

func buildArcheraDTO(c *insurance.Comparison, plan *insurance.Plan) (*archeraComparisonDTO, error) {
	m := &archeraMoneyMapper{}
	dto := archeraComparisonDTO{
		Title:                 archeraTitle,
		PlanID:                archeraSanitize(c.PlanID),
		FetchedAt:             c.FetchedAt.UTC().Format("2006-01-02T15:04:05Z"),
		Currency:              nil,
		PremiumIncluded:       true,
		MonthlyBasis:          archeraMonthlyBasis,
		UpfrontBasis:          archeraUpfrontBasis,
		PlanWide:              archeraPlanWideNote,
		Caveat:                archeraCaveat,
		Current:               m.totals(c.Current),
		Hypotheticals:         []archeraHypotheticalDTO{},
		Rows:                  []archeraRowDTO{},
		NonGatingDisclosure:   common.ArcheraNonGatingDisclosure,
		SponsorshipDisclosure: common.ArcheraSponsorshipDisclosure,
	}
	if plan != nil {
		calc := plan.IsCalculating
		dto.IsCalculating = &calc
	}
	for i := range c.Hypotheticals {
		h := &c.Hypotheticals[i]
		hd := archeraHypotheticalDTO{
			ContractTerm:               archeraSanitizePtr(h.ContractTerm),
			PaymentOption:              archeraSanitize(string(h.PaymentOption)),
			Totals:                     m.totals(h.Totals),
			DeltaMonthlyNetSavings:     m.dec(h.DeltaMonthlyNetSavings),
			DeltaMonthlyCommitmentCost: m.dec(h.DeltaMonthlyCommitmentCost),
			DeltaUpfrontCost:           m.dec(h.DeltaUpfrontCost),
			LineItems:                  []archeraLineItemDTO{},
		}
		for _, li := range h.LineItems {
			hd.LineItems = append(hd.LineItems, archeraLineItemDTO{
				LineItemID:           archeraSanitize(li.LineItemID),
				ActualTerm:           archeraSanitizePtr(li.ActualTerm),
				ActualPaymentOption:  archeraPayment(li.ActualPaymentOption),
				ActualCommitmentType: archeraSanitizePtr(li.ActualCommitmentType),
				Reason:               archeraSanitize(string(li.Reason)),
			})
		}
		dto.Hypotheticals = append(dto.Hypotheticals, hd)
	}
	for i := range c.Rows {
		r := &c.Rows[i]
		rd := archeraRowDTO{LineItemID: archeraSanitize(r.LineItemID), Current: m.offer(r.Current), Candidates: []archeraOfferDTO{}}
		for j := range r.Candidates {
			rd.Candidates = append(rd.Candidates, m.offer(r.Candidates[j]))
		}
		dto.Rows = append(dto.Rows, rd)
	}
	if m.err != nil {
		return nil, m.err
	}
	return &dto, nil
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

func renderArcheraComparison(dto *archeraComparisonDTO, format, key string) ([]byte, error) {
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

func renderArcheraJSON(w io.Writer, dto *archeraComparisonDTO) error {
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

func archeraTotalsLine(t archeraTotalsDTO) string {
	m := t.Monthly
	return fmt.Sprintf("commitment cost %s, cloud provider cost %s, premium %s, gross savings %s, net savings %s, covered on-demand %s (%s); upfront %s (%s)",
		archeraStr(m.CommitmentCostTotal), archeraStr(m.CloudProviderCost), archeraStr(m.Premium), archeraStr(m.GrossSavings),
		archeraStr(m.NetSavings), archeraStr(m.CoveredOnDemandCost), archeraMonthlyBasis, archeraStr(t.UpfrontCost), archeraUpfrontBasis)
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

func renderArcheraTable(w io.Writer, d *archeraComparisonDTO) error {
	var b strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	p("%s", d.Title)
	p("Plan: %s   Fetched: %s   Calculating: %s", d.PlanID, d.FetchedAt, archeraCalculatingStr(d.IsCalculating))
	p("%s", archeraCurrencyNote)
	p("%s", archeraBasisNote)
	p("%s", archeraDeltaNote)
	p("%s", d.PlanWide)
	p("%s", d.Caveat)
	p("")
	p("Current totals: %s", archeraTotalsLine(d.Current))
	for i := range d.Hypotheticals {
		h := &d.Hypotheticals[i]
		p("")
		p("Hypothetical %d: term %s, payment %s", i+1, archeraStr(h.ContractTerm), h.PaymentOption)
		p("  totals: %s", archeraTotalsLine(h.Totals))
		p("  delta vs current: monthly net savings %s, monthly commitment cost %s, upfront %s",
			archeraStr(h.DeltaMonthlyNetSavings), archeraStr(h.DeltaMonthlyCommitmentCost), archeraStr(h.DeltaUpfrontCost))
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

func writeArcheraOffer(p func(string, ...any), kind string, o archeraOfferDTO) {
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
	p("    %s", archeraTotalsLine(o.Totals))
	p("    delta vs current: monthly net savings %s, upfront %s, discount rate %s, breakeven days %s",
		archeraStr(o.DeltaVsCurrent.MonthlyNetSavings), archeraStr(o.DeltaVsCurrent.UpfrontCost),
		archeraStr(o.DeltaVsCurrent.DiscountRate), archeraStr(o.DeltaVsCurrent.BreakevenDays))
	if o.ArcheraProductSupport.Status == string(insurance.ProductSupportSupported) {
		p("    Archera product support: supported (underwriting allowance: unknown, customer eligibility: unknown; %s; %s)", o.ArcheraProductSupport.Source, o.ArcheraProductSupport.Evidence)
	} else {
		p("    Archera product support: unknown (underwriting allowance: unknown, customer eligibility: unknown)")
	}
}
