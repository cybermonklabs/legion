## For the reviewer

**Status:** Draft. This slice is paused while the lock-removal milestone is finished. It is not ready for review or merge.

**Outcome:** Daemon code can request compaction or a fresh session without making an HTTP request. The existing HTTP routes keep their responses and decisions.

**Issue and slice:** INFRA-8378, slice S4a of `local://plan-INFRA-8378.md`. This is the behavior-neutral refactor that precedes the automated recovery slice.

**Before and after:** The API package exposed zero recovery operations to non-HTTP callers; it now exposes two, `Recoveries.Compact` and `Recoveries.FreshSession`. The two HTTP routes, their status codes and response shapes do not change. `git diff --stat abc7d87c` reports 15 files, +1,048/−1,223 lines.

## Design

`Recoveries` uses the claim store, supervisor and route decisions supplied at construction. Construction refuses nil route decisions, so a daemon caller must use the same decision set as its HTTP server. The HTTP routes wrap their existing server. The effects return a response, and a `Refusal` when the operation cannot run. `FreshSession` also reports whether a process was started.

The working plan sketched a `Refusal` containing only status, code and message. Its route adapter now retains the structured pause response, the sentence-only missing-claim refusal, and fresh-session's caller-contract shaping and three-valued outcome. This preserves existing observable distinctions rather than changing them to fit the sketch.

No API contract entry or daemon API version bump is added: the HTTP/JSON contract is unchanged. No changelog fragment is added for this internal refactor. The existing test helpers were moved to the effect boundary; the new route comparisons exercise the HTTP adapter, including the three distinctions above.

## Verification

- The API package passed with `-race` against PostgreSQL and in-process NATS at the original base (`daemon-go-x7qv6`) and on the integration-base tree before the constructor change (`daemon-go-zw5nb`). The final suite did not finish before the pause.
- The effect/route comparison and seven named contract and caller checks passed with `-race` (`daemon-go-9nm4p`). After requiring shared decisions, seven targeted checks passed (`daemon-go-zlpws`), including the route and effect holding the supplied decision set.
- Build, vet and golangci-lint v2.15.0 passed on the integration-base tree before the constructor change (`daemon-go-p6hf2`). Final tool checks and Gazelle did not finish before the pause.
- On the earlier effect tree, changing the missing-claim code and clearing `AfterStop` made their two comparison cases fail while successful compaction passed (`daemon-go-wp9wb`). Removing the structured pause payload made the paused-project case fail while successful compaction passed (`daemon-go-jmnz6`). Returning `started=false` when a restarted phase task waits for a slot failed both relevant cases while the waiting-for-admission control passed (`daemon-go-mb25q`). The final shared-decision mutation did not finish before the pause.

## Scope and rollout

All changed production files are in `packages/daemon/internal/api`; no prompt or skill text changes in this behavior-neutral slice. The new Go operations have no production caller yet; the following slice will call them. The HTTP routes continue to use the same server and decisions, and no migration or compatibility shim is introduced.

The additional test files `harness_test.go`, `compact_test.go` and `pause_test.go` give the route and effect the same decision set. They are outside the working plan's named file list; the shared-decision constructor requires them.

## Hardening ledger

- The new BUILD entries were edited by hand. The first Gazelle run found only its temporary driver. The corrected run did not finish before the pause.
- A draft empty API-contract entry was removed: the route contract did not change, so it must not move the daemon API version.

## Changed interfaces

Search: `git grep -n 'NewRecoveries(\|\.Compact(\|\.FreshSession(' -- packages/daemon/internal`.

- `api.Recoveries.Compact` and `FreshSession` are new package APIs. The routes and the effect share the same server decisions; the following slice is their first daemon caller. They ship in the same Go module, with no shim.
- `Refusal` is a Go value, not a new wire shape. The HTTP adapter retains the existing status, sentence-only refusal and structured pause fields.
