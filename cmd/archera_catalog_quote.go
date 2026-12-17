package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/LeanerCloud/cloud-commitments-go/pkg/insurance"
	"github.com/spf13/cobra"
)

const archeraCatalogNote = "Read-only Beta catalog quote (spec-derived; requires #798 live verification). " +
	"Figures are exact vendor decimals with Archera premium included, never a bindable quote or a purchase; no currency is supplied."

type archeraCatalogOptions struct {
	OrgID         string
	Format        string
	InstanceType  string
	Region        string
	Platform      string
	Tenancy       string
	Term          string
	PaymentOption string
	Count         int
}

var archeraCatalogOpts = archeraCatalogOptions{Format: "table"}

var archeraCatalogQuoteCmd = &cobra.Command{
	Use:   "archera-catalog-quote",
	Short: "Show a read-only Archera Beta catalog quote for an EC2 RI shape",
	Long: `Look up the Archera Beta v1 catalog quote for one AWS EC2 Reserved Instance
shape, identified by explicit flags. Read-only, opt-in, and off by default:
it is independent of --purchase and makes no Archera request unless invoked.

Contract basis: spec-derived from Archera Beta catalog docs; requires #798 live verification.

Configuration (default off; there is no flag for the API key):
  ARCHERA_API_KEY   Archera API key (environment only)
  ARCHERA_ORG_ID    Archera organization UUID (or --org-id)`,
	Args:          cobra.NoArgs,
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE:          runArcheraCatalogQuote,
}

func init() {
	rootCmd.AddCommand(archeraCatalogQuoteCmd)
	f := archeraCatalogQuoteCmd.Flags()
	o := &archeraCatalogOpts
	f.StringVar(&o.OrgID, "org-id", "", "Archera organization UUID (default: $"+archeraEnvOrgID+")")
	f.StringVar(&o.Format, "format", "table", "Output format: table or json")
	f.StringVar(&o.InstanceType, "instance-type", "", "EC2 instance type, such as m5.large (required)")
	f.StringVar(&o.Region, "region", "", "AWS region, such as us-east-1 (required)")
	f.StringVar(&o.Platform, "platform", "", "Operating system platform, such as Linux/UNIX (required)")
	f.StringVar(&o.Tenancy, "tenancy", "", "Instance tenancy, such as default (required)")
	f.StringVar(&o.Term, "term", "", "Commitment term: 1yr or 3yr (required)")
	f.StringVar(&o.PaymentOption, "payment-option", "", "Payment option: no_upfront, partial_upfront or all_upfront (required)")
	f.IntVar(&o.Count, "count", 0, "Positive instance count, 1..10000 (required)")
}

var archeraCatalogTerms = map[string]common.Term{
	"1yr": common.Term1Year,
	"3yr": common.Term3Year,
}

var archeraCatalogPayments = map[string]common.PaymentOption{
	"no_upfront":      common.PaymentNoUpfront,
	"partial_upfront": common.PaymentPartialUpfront,
	"all_upfront":     common.PaymentAllUpfront,
}

func archeraCatalogRecommendation() (*common.Recommendation, error) {
	o := archeraCatalogOpts
	fields := []struct {
		flag, value string
	}{
		{"instance-type", o.InstanceType},
		{"region", o.Region},
		{"platform", o.Platform},
		{"tenancy", o.Tenancy},
	}
	for _, fld := range fields {
		if _, err := archeraQuoteText(fld.flag, fld.value); err != nil {
			return nil, err
		}
	}
	term, ok := archeraCatalogTerms[o.Term]
	if !ok {
		return nil, errors.New("--term must be 1yr or 3yr (exact case)")
	}
	payment, ok := archeraCatalogPayments[o.PaymentOption]
	if !ok {
		return nil, errors.New("--payment-option must be no_upfront, partial_upfront or all_upfront (exact case)")
	}
	if o.Count < 1 || o.Count > MaxReasonableInstances {
		return nil, fmt.Errorf("--count must be an integer between 1 and %d", MaxReasonableInstances)
	}
	return &common.Recommendation{
		Provider:       common.ProviderAWS,
		Service:        common.ServiceEC2,
		Region:         o.Region,
		ResourceType:   o.InstanceType,
		CommitmentType: common.CommitmentReservedInstance,
		Term:           term,
		PaymentOption:  payment,
		Count:          o.Count,
		Details: &common.ComputeDetails{
			InstanceType: o.InstanceType,
			Platform:     o.Platform,
			Tenancy:      o.Tenancy,
			Scope:        "Region",
		},
	}, nil
}

type archeraCatalogQuoteOutput struct {
	Quote                 *insurance.CatalogRecommendationDTO `json:"quote"`
	Status                string                              `json:"status"`
	Reason                string                              `json:"reason"`
	PricingStatus         string                              `json:"pricing_status,omitempty"`
	Message               string                              `json:"message"`
	Note                  string                              `json:"note"`
	NonGatingDisclosure   string                              `json:"non_gating_disclosure"`
	SponsorshipDisclosure string                              `json:"sponsorship_disclosure"`
}

func runArcheraCatalogQuote(cmd *cobra.Command, _ []string) error {
	o := archeraCatalogOpts
	if o.Format != "table" && o.Format != "json" {
		return errors.New("--format must be table or json")
	}
	rec, err := archeraCatalogRecommendation()
	if err != nil {
		return err
	}
	key, orgID, err := archeraOrgSettings(o.OrgID)
	if err != nil {
		return err
	}
	client, err := insurance.NewClient(insurance.Config{APIKey: insurance.NewSecret(key), OrgID: orgID}, archeraHTTPClient)
	if err != nil {
		return archeraSafeError(err, key)
	}
	ctx, cancel := context.WithTimeout(cmd.Root().Context(), 60*time.Second)
	defer cancel()
	quote, err := insurance.QuoteCatalogRecommendation(ctx, client, rec)
	if err != nil {
		return archeraFormatQuoteError("archera catalog quote failed", err, key)
	}
	out := archeraCatalogQuoteResult(quote, key)
	body, err := archeraCatalogQuoteRender(&out, o.Format, key)
	if err != nil {
		return err
	}
	_, err = cmd.OutOrStdout().Write(append(body, '\n'))
	return err
}

var archeraCatalogMessages = map[insurance.RecommendationQuoteStatus]string{
	insurance.QuoteStatusUnavailable: "No catalog SKU or priced offer comparison could be resolved for this shape.",
	insurance.QuoteStatusAmbiguous:   "More than one Archera catalog SKU matches this shape, so none is shown.",
	insurance.QuoteStatusIneligible:  "This shape is not eligible for the Archera EC2 RI catalog matcher; Archera was not called.",
}

func archeraCatalogQuoteResult(q *insurance.CatalogRecommendationQuote, key string) archeraCatalogQuoteOutput {
	out := archeraCatalogQuoteOutput{
		Status:                string(q.Status),
		Reason:                archeraSanitize(string(q.Reason)),
		PricingStatus:         archeraSanitize(string(q.PricingStatus)),
		Note:                  archeraCatalogNote,
		NonGatingDisclosure:   common.ArcheraNonGatingDisclosure,
		SponsorshipDisclosure: common.ArcheraSponsorshipDisclosure,
	}
	if q.Status == insurance.QuoteStatusQuote && q.Quote != nil {
		out.Quote = q.Quote
		out.Message = "One Archera catalog SKU matched this EC2 RI shape."
	} else {
		out.Message = archeraQuoteNoQuote + ": " + archeraCatalogMessages[q.Status]
	}
	archeraMaskComparisonStrings(reflect.ValueOf(&out).Elem(), key)
	return out
}

func archeraCatalogQuoteRender(out *archeraCatalogQuoteOutput, format, key string) ([]byte, error) {
	body, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return nil, err
	}
	if archeraJSONHasKey(body, key) {
		return nil, errors.New("catalog quote output cannot be safely displayed")
	}
	if format == "json" {
		return body, nil
	}
	table := archeraCatalogQuoteTable(out)
	if strings.Contains(archeraSkeleton(string(table)), archeraSkeleton(key)) {
		return nil, errors.New("catalog quote output cannot be safely displayed")
	}
	return table, nil
}

func archeraCatalogQuoteTable(out *archeraCatalogQuoteOutput) []byte {
	var b bytes.Buffer
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(&b, format+"\n", args...) }
	p("Archera Beta catalog quote (read-only)")
	if out.Reason == "" {
		p("Status: %s", out.Status)
	} else {
		p("Status: %s (%s)", out.Status, out.Reason)
	}
	if out.PricingStatus != "" {
		p("Pricing status: %s", out.PricingStatus)
	}
	p("%s", out.Message)
	if q := out.Quote; q != nil {
		p("SKU: %s (%s)   Quantity: %d   On-demand baseline (monthly): %s",
			q.SKUID, q.ProviderSKUID, q.Quantity, archeraStr(q.OnDemandBaselineCost))
		p("Currency: %s   Premium included: %t   Has guaranteed: %t   Fetched at: %s",
			q.CurrencyNote, q.PremiumIncluded, q.HasGuaranteed, q.FetchedAt)
		for i := range q.Guaranteed {
			writeCatalogCandidate(p, "Guaranteed", &q.Guaranteed[i])
		}
		for i := range q.Native {
			writeCatalogCandidate(p, "Native", &q.Native[i])
		}
		for i := range q.Targets {
			t := &q.Targets[i]
			p("Target %s/%s: actual term %s, payment %s, type %s, reason %s, offer %s",
				archeraStr(t.RequestedTerm), archeraStr(t.RequestedPaymentOption),
				archeraStr(t.ActualTerm), archeraStr(t.ActualPaymentOption),
				archeraStr(t.ActualCommitmentType), t.ActualTermReason, archeraStr(t.OfferID))
		}
	}
	p("%s", out.Note)
	p("%s", out.NonGatingDisclosure)
	p("%s", out.SponsorshipDisclosure)
	return bytes.TrimRight(b.Bytes(), "\n")
}

func writeCatalogCandidate(p func(string, ...any), label string, c *insurance.CatalogCandidateDTO) {
	p("%s candidate %s: %s %s, region %s, term %s, payment %s, selected %s, discount %s, breakeven %s, upfront %s",
		label, c.OfferID, c.Provider, c.CommitmentType, archeraStr(c.Region),
		archeraStr(c.ContractTerm), archeraStr(c.PaymentOption), archeraStr(c.SelectedAmount),
		archeraStr(c.DiscountRate), archeraStr(c.BreakevenDays), archeraStr(c.UpfrontCost))
	if c.GuaranteedDisplayName != nil {
		p("  Archera offer name: %s", *c.GuaranteedDisplayName)
	}
	p("  %s", archeraTotalsLine(c.Monthly, c.UpfrontCost))
}
