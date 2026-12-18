# Offline ladder planning

`cudly ladder plan --input-json <file> [--format table|json]` builds and
validates a commitment ladder plan from a local JSON file. It is offline and
read-only: it makes no network call, reads no credentials and performs no
purchase. The default format is table.

The input file must be a file, not a directory, of at most 1 MiB. Unknown fields and
trailing data after the JSON document are rejected. The file has two required
top-level objects, `config` and `plan_input`.

## config

`config` holds the ladder configuration: `scope` (`provider` and `account_id`),
`mode`, `cadence`, `max_hourly_commit_per_run` (optional), `ramp`,
`target_coverage_pct`, `buffer_fraction`, `baseline_percentile`,
`lookback_days`, `max_actions_per_run` and `buffer_utilization_threshold_pct`.
The pkg/ladder configuration validator checks the values, and errors are
prefixed with `config:`. The finished plan is then always validated and checked
against the run limits and the `max_actions_per_run` cap. Only the check against
`max_hourly_commit_per_run` depends on that field being set.

## plan_input

- `scope`: must equal `config.scope`, otherwise the command fails.
- `now`: RFC3339 timestamp, required.
- `target_usd_per_hour`: optional decimal string, must be 0 or greater.
- `baseline`: `basis`, `lookback_days` (0 or greater), `percentile` (finite,
  0 to 100), and the optional decimal strings `low_water_usd_per_hour` and
  `stable_usd_per_hour` (each finite and 0 or greater), plus `stable_usd_per_hour_by_family` (family key to
  decimal string, each value 0 or greater, no blank keys).
- `result`: required. Holds `net_existing_usd_per_hour` (required, 0 or
  greater), `allocations`, `reshapes` and `holds`.
- `tranches`: required. Holds `tranches` and `holds`.

Every rational is a decimal or fraction string such as `"1.25"` or `"5/4"`,
including tranche amounts and rates. A rational has at most 64 characters and an
exponent of at most 3 digits. The empty string, whitespace, `0x`, `0b` and `0o`
prefixes, `_` separators and fractions whose sides are not integers (such as
`"1.5/2"`) are rejected, so an explicit `"commitment_rate": ""` fails. JSON
numbers are not accepted for these fields.

### Allocations

Each entry in `result.allocations` has `layer`, `family`, `rationale`,
`data_sources` and three rational fields:

| Field | Rule |
|-------|------|
| `gap_usd_per_hour` | Required, greater than 0 |
| `on_demand_equivalent_usd_per_hour` | Optional, 0 or greater |
| `rate` | Optional, greater than 0 and at most 1 |

Errors name the entry, for example `plan_input: result.allocations[2].rate must be in (0, 1]`.

### Reshapes and holds

Entries in `result.reshapes`, `result.holds` and `tranches.holds` carry
`action`, `layer`, `family`, `term`, `payment_option`, `rationale`,
`data_sources` and an optional decimal string `amount_usd_per_hour`.

### Tranches

Each entry in `tranches.tranches` has `id`, `run_id`, `step_index`, `layer`,
`family`, `term`, `payment_option`, `amount_usd_per_hour` (required; an empty
value fails with `plan_input: tranches.tranches[0].amount_usd_per_hour is
required`) and the optional `commitment_rate`. In addition:

- `fire_after` is an RFC3339 timestamp, required.
- `fired_at` is an optional RFC3339 timestamp.
- `status` is parsed by `ladder.ParseTrancheStatus`: `scheduled`, `fired`,
  `completed`, `failed` or `canceled`. The legacy spelling `cancelled` reads
  as `canceled`. Any other value fails with the tranche index in the message.

## Output

Table output shows the scope, target, existing and gap amounts, the immediate
and total planned USD per hour, one line per layer and one line per planned
action. JSON output is the pkg/ladder plan summary, indented, with a trailing
newline. Account IDs and rationale text are cleaned of terminal control
characters in table output.

To inspect ladders saved on the platform instead, see
[platform-ladder](platform-ladder.md).
