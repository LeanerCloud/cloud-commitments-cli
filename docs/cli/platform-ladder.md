# Saved platform ladder inspection

`cudly platform-ladder` reads saved ladder data from the platform. It has four
read-only subcommands, each making GET requests only and never a purchase or
modification:

| Subcommand | Endpoint | Shows |
|------------|----------|-------|
| `configs` | `/api/ladder/configs` | Saved ladder configurations |
| `runs` | `/api/ladder/runs` | Runs for one account |
| `run <id>` | `/api/ladder/runs/<id>` | One run with its tranches |
| `tranches` | `/api/ladder/tranches` | Tranche timeline for one account |

Every subcommand accepts `--format table|json` (default `table`). `run`
requires exactly one argument, which must be a UUID.

## Environment

The platform connection is shared with
[platform-plan](platform-plan.md) and is configured only through environment
variables. There are no credential flags.

- `CUDLY_PLATFORM_URL`: the platform origin. It must be an HTTPS origin with no
  credentials, path, query or fragment. The command fails if it is unset or
  has an invalid port.
- `CUDLY_PLATFORM_USER_API_KEY`: a previously issued, scoped platform user API
  key, sent as the `X-API-Key` header. The command fails if it is unset or
  contains characters outside printable ASCII. Do not use an infrastructure
  admin key.
- `CUDLY_PLATFORM_MAX_RESPONSE_BYTES` (optional): the largest response body the
  CLI reads, in bytes. The default is 1048576 (1 MiB). Set a base-10 whole
  number from 1024 to 33554432 (32 MiB); any other value fails before a request
  is made; leading zeros are allowed. The limit applies to each response
  separately, so a paginated timeline is read page by page. Raise it when a command fails with "response exceeds the ... byte
  limit", for example for a scope with many tranches.

The server enforces permissions and account scope. Redirects are refused,
each response is limited to 1 MiB by default, and the whole command runs under a
30-second deadline.

## Selecting an account and provider

`runs` and `tranches` require both flags:

- `--account-id`: the platform cloud account ID.
- `--provider`: must be `aws`. The platform ladder timeline is AWS-only, and
  other providers are rejected before any request. A non-AWS account would be
  answered by the server with HTTP 501 in any case.

## Pagination

`runs` and `tranches` accept a cursor pair:

- `--after-created-at`: a non-zero RFC3339 timestamp.
- `--after-id`: a UUID.

The two flags must be given together. The CLI follows `next_cursor` itself and
combines the pages into one result, up to 20 pages. It fails if the server
returns an invalid cursor, repeats a cursor that did not advance, or exceeds
the page limit. The platform currently reads the whole scope from one snapshot
and sets no `next_cursor` for either `runs` or `tranches`, so in practice each
command makes one request and the response limit applies to the entire
result.

## Output

All strings from the server are cleaned of terminal control characters before
display, including keys and values inside raw JSON fields. Output that would
reflect the API key is refused. Rejection or cancellation before output starts
emits no result; once a write starts it cannot be retracted.

To plan offline from a JSON file, see [ladder plan](ladder.md).
