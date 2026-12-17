# Archera Beta catalog quote

`cudly archera-catalog-quote` is opt-in, read-only, and off by default. It
resolves an AWS EC2 Reserved Instance shape against Archera's Beta v1 catalog
endpoints and prints hypothetical guaranteed and native candidate offers. It
performs no purchase, enrollment, or audit write, is independent of `--purchase`,
and makes no Archera request unless explicitly invoked.

> **Contract basis:** Spec-derived from Archera's Beta v1 Catalog API
> documentation; requires live verification (`#798`).

## Configuration

There is no flag for the API key.

| Setting | Source | Secret |
|---------|--------|--------|
| `ARCHERA_API_KEY` | environment only | yes |
| `ARCHERA_ORG_ID` | `--org-id` or environment | no |

## Usage

```bash
cudly archera-catalog-quote --format json \
  --instance-type m5.large --region us-east-1 --platform Linux/UNIX \
  --tenancy default --term 1yr --payment-option no_upfront --count 2
```

All identity flags are required and validated before any Archera request:
`--term` accepts `1yr` or `3yr`, `--payment-option` accepts `no_upfront`,
`partial_upfront`, or `all_upfront`, and `--count` must be `1..10000`.
`--format` accepts `table` (default) or `json`. No cloud account, platform, or
user identifiers are sent to Archera.

## Output

When one reservable catalog SKU matches and pricing succeeds, `quote` holds the
canonical `CatalogRecommendationDTO` (`guaranteed_candidates`,
`native_candidates`, `targets`, `ondemand_baseline_monthly_cost`, `currency:
null`, `premium_included: true`, and exact decimal strings). Otherwise `quote`
is `null` and `status` reports `unavailable`, `ambiguous`, or `ineligible`
(alongside `pricing_status` when returned by Archera). Failed vendor calls
emit fixed, sanitized error text without vendor body echoes.
