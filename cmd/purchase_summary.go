package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

const unknownCurrency = "currency not reported"

// moneyTotals sums amounts per currency so a mixed-currency run is never
// added up into one meaningless number.
type moneyTotals map[string]float64

func (m moneyTotals) add(currency string, amount float64) {
	currency = strings.ToUpper(strings.TrimSpace(currency))
	if currency == "" {
		currency = unknownCurrency
	}
	m[currency] += amount
}

// format prints two decimals, or the exact value when exact is set (hourly
// commitments can be as small as 0.001).
func (m moneyTotals) format(unit string, exact bool) string {
	currencies := make([]string, 0, len(m))
	for c := range m {
		currencies = append(currencies, c)
	}
	sort.Strings(currencies)
	parts := make([]string, 0, len(currencies))
	for _, c := range currencies {
		amount := fmt.Sprintf("%.2f", m[c])
		if exact {
			amount = strconv.FormatFloat(m[c], 'f', -1, 64)
		}
		parts = append(parts, fmt.Sprintf("%s %s%s", amount, c, unit))
	}
	return strings.Join(parts, " + ")
}

func savingsPlanHourly(d common.ServiceDetails) (hourly float64, currency string, ok bool) {
	switch v := d.(type) {
	case *common.SavingsPlanDetails:
		if v != nil {
			return v.HourlyCommitment, v.Currency, true
		}
	case common.SavingsPlanDetails:
		return v.HourlyCommitment, v.Currency, true
	}
	return 0, "", false
}

// purchaseRunSummary describes what a confirmation authorizes: row count,
// upfront and recurring money, Savings Plan hourly commitment, the term and
// payment mix, and the paying account. Savings Plans carry a placeholder
// Count of 1, so the instance count alone says nothing about their size.
func purchaseRunSummary(recs []common.Recommendation, account string) string {
	upfront, recurring, hourly := moneyTotals{}, moneyTotals{}, moneyTotals{}
	var instances, recurringUnknown, upfrontUnknown int
	var estSavings float64
	for i := range recs {
		r := &recs[i]
		instances += r.Count
		estSavings += r.EstimatedSavings
		if common.UpfrontPriceUnknown(*r) {
			upfrontUnknown++
		} else {
			upfront.add(r.CommitmentCurrency, r.CommitmentCost)
		}
		if r.RecurringMonthlyCost != nil {
			recurring.add(r.CommitmentCurrency, *r.RecurringMonthlyCost)
		} else {
			recurringUnknown++
		}
		if h, cur, ok := savingsPlanHourly(r.Details); ok {
			hourly.add(cur, h)
		}
	}
	if account == "" {
		account = "unknown"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "About to purchase %d recommendation row(s) (%d instances; Savings Plans count as 1)\n", len(recs), instances)
	fmt.Fprintf(&b, "  Paying account:          %s\n", account)
	fmt.Fprintf(&b, "  Total upfront:           %s\n", totalLine(upfront, upfrontUnknown, "upfront"))
	fmt.Fprintf(&b, "  Total recurring monthly: %s\n", totalLine(recurring, recurringUnknown, "monthly"))
	if len(hourly) > 0 {
		fmt.Fprintf(&b, "  Savings Plan commitment: %s\n", hourly.format("/hour", true))
	}
	fmt.Fprintf(&b, "  Term / payment:          %s\n", termPaymentMix(recs))
	fmt.Fprintf(&b, "  Estimated monthly savings: $%.2f\n", estSavings)
	return b.String()
}

// totalLine prints "unknown" instead of a zero when no row contributed a known
// amount, so missing data never reads as a free purchase.
func totalLine(m moneyTotals, unknownRows int, what string) string {
	var out string
	if len(m) == 0 {
		out = "unknown"
	} else {
		out = m.format("", false)
	}
	if unknownRows > 0 {
		out += fmt.Sprintf(" (%d row(s) have no %s figure)", unknownRows, what)
	}
	return out
}

func termPaymentMix(recs []common.Recommendation) string {
	mix := map[string]int{}
	for i := range recs {
		mix[fmt.Sprintf("%v / %v", recs[i].Term, recs[i].PaymentOption)]++
	}
	keys := make([]string, 0, len(mix))
	for k := range mix {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s x%d", k, mix[k]))
	}
	return strings.Join(parts, ", ")
}
