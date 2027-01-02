**Outcome:** a person reads their own tokens at `GET /api/v2/tokens`, a page at a time. `GET /api/v2/me/agent-tokens` stays and answers as before.

**Why:** the list is the last of the four operations of this kind (INFRA-10470, for INFRA-2946). It is the first list on Huma whose pages follow the place of a row, with the shared paging of INFRA-10471.

**Change:**

- **`tokens.List` in `packages/envoy/dispatchops/tokens`** declares the operation. Its answer is `{items, total, next}`. `limit` goes from 0 to 200 and is 50 without one. `limit=0` answers the total alone.
- **Who sees what is as at the old address.** A person and an administrator get their own tokens alone. A token that lists projects leaves out each other token that lists a project which the request may not see, and `total` does not count it. Both addresses take their rows from the same SQL.
- **Who decides which tokens a caller sees: the statement itself**, in `packages/envoy/internal/dispatch/api/access/agent_tokens.go`.
  - `agentTokensReached` (line 170) takes the tokens whose `owner` is the acting person, and holds each that writes to `agentTokenInReach` (line 101): the request sees every row, or the token is the one that sends the request, or each project that the token lists is one that the request sees.
  - `agentTokenReachOf` (line 86) reads what the request sees, before the statement runs.
  - The statement runs as the tables' owner, in `agentTokenPage` (line 212), under the owner rule `ManagesPersonalTokens` (`packages/envoy/internal/dispatch/platform/ownerrule/tokens.go`, line 6). So the database's rules on rows do not choose the rows here, and the operation does not set `OnRequestPool`. The old address reads in the same way (line 188).
- **The page and its `total` come from one statement**, so they are of one moment.
- **`platform/resource` leaves the waiting list of the dead-code check**, because this list is the first caller of its paging.
- **No answer holds a token's secret.**

**What a client can notice, if it moves from the old address to the new one:**

| Request | Old answer | New answer |
| --- | --- | --- |
| `?limit=201` | `400 INVALID_LIMIT` | `400 INVALID_INPUT`, and `input` is `limit` |
| `?offset=50` | the page at that offset | `400 QUERY_KEY_UNKNOWN`: a client follows `next` |
| a token made between two pages | moves the rows behind it, so the next page repeats one | moves nothing |

**Proven by:** see `## Verification`.

**Not proven:** nobody calls the new address yet. The Settings page still reads the old one.

## Verification

RUNS
