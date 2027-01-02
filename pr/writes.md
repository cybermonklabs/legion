**Outcome:** Huma reads the requests of five calls of Legion's daemon to Dispatch, so Dispatch's old request decoder can go without them.

**Why:** Dispatch moves each call from its old request decoder to Huma, and the old decoder goes on 6 January. INFRA-10582 moves these five.

**Change:**
- `PUT /api/internal/projects/{key}/controller`, `PUT …/fence`, `POST …/outages`, `GET /api/internal/repositories/{owner}/{repo}` and `POST /api/v2/projects/{key}/delivery-rank` take, store, publish and answer what they did.
- A request that is not well formed gets Huma's refusal: 400 `INVALID_INPUT`, `CAP_EXCEEDED` or `QUERY_KEY_UNKNOWN`, which names the member that is wrong. Before, it was `INVALID_JSON`, `INVALID_BODY`, `INVALID_PROJECT`, `INVALID_QUERY`, `NUL_CHARACTER` or `INVALID_UTF8`.
- A person's `PUT …/controller` with a `revision` that is no whole number is 400. Before, Dispatch ignored it. A person's `revision` that is a number is still ignored.
- A write of an outage whose answer was lost after its commit gets its record again under the same key, at the new address as at the old one.
- The old addresses under `/api/v2` of the first four calls answer as before, and share their request keys with the new ones.

**Proven by:** `packages/envoy/cmd/dispatch-side-by-side`, which sends one set of requests to the code before and the code after, each write two times under one key, and compares the answers, the rows and the events. @@SBS@@

**Not proven:** @@NOT@@

Chain: this stands on #22664 (`legion/INFRA-10582.project-calls` at `0ee247d02530ed1451bf01505536115a34993cb5`) and holds the head of #22782 (`a3eead785c5050e15c29bf492f085f4e66ec0740`), whose recovery of a write with a lost answer it uses. It does not stand on #23335, and either of the two can land first.

## Contract change census

| Contract | Producer | Readers | What changes for them |
| --- | --- | --- | --- |
| The five calls | Dispatch's server | the daemon: `packages/daemon/internal/dispatch/client.go` (controller, repositories) and `outage.go`. No program of this tree raises the fence yet. The `dispatch delivery-rank` command reads the rank of named issues, and so does the daemon until #23335. | nothing in a request that was taken, but for a person's `revision` above; the codes of a malformed request |
| `POST /api/v1/projects/{key}/delivery-rank` | Dispatch's server | the releases of the clients before `/api/v2` | nothing: it has a row of its own now, which INFRA-10590 ends |
| `ProjectControllerInput`, `LegionFenceAnswer` and `DeliveryRankUnread` of the published documents | `dispatchwire`, `dispatchops` | who reads the OpenAPI documents | the members are the same; the schemas are Huma's |

- **Search for a reader of the old codes:** `git grep -nE 'INVALID_JSON|INVALID_BODY|INVALID_PROJECT\b|INVALID_QUERY|NUL_CHARACTER|INVALID_UTF8'` over `packages/daemon`, `packages/pi-legion/src`, `packages/pi-envoy/src`, `packages/claude-envoy/src`, `packages/pi-shared/src`, `packages/dispatch/src`, `plugins` and `scripts`, without tests, generated files and changelogs, finds none.
- **Order of the rollout:** the server alone. No client needs a change.

## Verification

@@RUNS@@

The side-by-side program now pairs the numbers of Postgres transactions in a `bigint` column, as `delivery_rank_order_wakes` holds them. Before, it named a difference for each such row (`TestABigintThatHoldsATransactionsNumberIsPaired`).

Checks: `dispatch results --issue INFRA-10582`, at `@@HEAD@@`.
