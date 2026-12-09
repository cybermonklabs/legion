# admission-signals.sh

`scripts/e2e/admission-signals.sh` runs all nine rows of `TestAdmissionSignalsLive` through [the live-daemon harness](lib/live-daemon-proof.md).
It runs real Dispatch, its real authorization broker, the daemon and PostgreSQL on isolated databases, with a private NATS server.
It needs Go, git, jj 0.38 or later, Bun with the checkout's dependencies installed, awk, Python 3 and a loopback `LEGION_TEST_PG_DSN`.
The script gives the broker that same test server as `BROKER_TEST_DATABASE_URL`; it uses no deployed credential or service.
The hosted E2E workflow builds Dispatch from its checkout and installs the Bun prerequisites for this script.

Build the programs separately, then run the proof:

```bash
mkdir -p "$TMPDIR/admission-signals-bin"
GOMAXPROCS=2 GOFLAGS=-p=1 GOGC=50 go -C packages/envoy build -o "$TMPDIR/admission-signals-bin/dispatch" ./cmd/dispatch
GOMAXPROCS=2 GOFLAGS=-p=1 GOGC=50 go -C packages/daemon build -o "$TMPDIR/admission-signals-bin/legion" ./cmd/legion
GOMAXPROCS=2 GOFLAGS=-p=1 GOGC=50 go -C packages/daemon test -c -tags e2e -o "$TMPDIR/admission-signals-bin/driver" ./internal/daemon
LEGION_E2E_ADMISSION_DISPATCH_BIN="$TMPDIR/admission-signals-bin/dispatch" \
  LEGION_E2E_ADMISSION_CURRENT_BIN="$TMPDIR/admission-signals-bin/legion" \
  ADMISSION_SIGNALS_DRIVER="$TMPDIR/admission-signals-bin/driver" \
  ADMISSION_SIGNALS_EVIDENCE_DIR="$TMPDIR/admission-signals-evidence" \
  bash scripts/e2e/admission-signals.sh
```

`LEGION_E2E_ADMISSION_DISPATCH_BIN` is required and must be executable.
The other two binaries are optional: the harness builds its driver when `ADMISSION_SIGNALS_DRIVER` is unset, and the shared build helper builds the CLI when `LEGION_E2E_ADMISSION_CURRENT_BIN` is unset.
The entry script sets `LEGION_E2E_REPO_ROOT` to its checkout.
The prebuilt driver reads that checkout's launch golden independently of its working directory.
The default test deadline is 20 minutes; `ADMISSION_SIGNALS_TIMEOUT` changes that deadline, not the row selection.
A missing prerequisite, a skipped test or a selection that runs no test is a failure, not a pass.

## Rows and observations

Every start and continuation below includes a task taken over the daemon's actual shimwire protocol, correlated with the persisted phase entry, claim's served entry and run permit.
A slot, a runtime launch or an outbox enqueue alone does not satisfy the delivery assertion.
The runtime simulates clean issue pods and role processes; it decides neither admission nor authorization.
The signal reader is the production collector, not the controlled callbacks used by the provider's separate continuation and Force proofs.

| Row | Required observation |
| --- | --- |
| `new-rank` | Dispatch's stored decision and unchanged HTTP response put an inherited prerequisite ahead of better own-board ranks and a lower-ranked P0; ordinary starts follow that order. |
| `limit-breach` | The CLI enables signals and sets below-value and equality limits; a real unfinished Dispatch prerequisite of the started run gives back its slot, both ordinary and P0 new runs wait with that free capacity, and state and held-start logs give queue, value and limit. |
| `return-after-restart` | The started run waits on that unresolved prerequisite, its planner completes while it waits, its actual idle producer releases compute, and the daemon restarts while it waits; resolving the dependency returns its slot above a full ceiling in the resolving transaction with the same permit and delivers the implementer task that completion owed. |
| `continued-transition` | Phase completion, send-back and an idle-released claim's recreation deliver work under a full ceiling and binding signal without replacing the permit. |
| `architect-reopen` | Architect design starts before any phase worker, waits and resumes above the ceiling, then exits; its reopened generation has no inherited permit, slot or task. |
| `force-scope` | Real personal credentials minted with and without `force-start` get a delivered authorized start or a real scope refusal with no authorization record or task. |
| `force-ineligible` | Scoped requests behind an actual closed design gate or unfinished dependency return Dispatch's correlated refusal and produce no permit or task. |
| `rank-current` | A transparent proxy holds an actual Dispatch answer after membership changes; with capacity and signal permission available, the stale stored decision starts nothing, and releasing the real answer restores admission. |
| `settings` | Raising the limit starts ranked ordinary work without restart; restart preserves settings, actors, timestamps and record entries; invalid limits change nothing; clear-limit removes only that limit; switch-off preserves the ceiling, current rank, Force authorization and eligibility while removing the signal hold. |

The merge-queue source is `packages/daemon/internal/daemon/testdata/queue/timeline-4910.json`.
Only its event timestamps move, together, to keep the recording inside the six-hour window.
The earlier-boot seed contains source coverage and the first queue entry, not a numeric reading.
The daemon reads the remaining timeline through its real GitHub boot collector and computes the median of the recorded waits, 3 hours 27 minutes 43.5 seconds.
The proof also retains the rejection of fractional kill limits and the absence of a provider `refusals` series.

`ADMISSION_SIGNALS_EVIDENCE_DIR`, or the fresh directory the script prints, keeps the harness output, daemon log, CLI state snapshots and `signals.jsonl`.
The JSONL contains recorded source events, real rank responses, request and decision identities, permits, task entries, protocol delivery identities and outcomes.
Private fixture credentials stay in the fixture's temporary directory and are not evidence.
This proof needs no browser fixtures.

## Scratch-only negative controls

Run the candidate proof first on the hosted or build surface, then apply each mutation separately in an isolated source copy of that candidate.
Keep its unmodified source snapshot, binaries and logs outside the proof's temporary directory.
Rebuild every binary reached by the mutation and rerun the same full command above with a separate evidence directory.
The changed test remains the judge; do not change its assertions or replace Dispatch's replies.
Restore the exact source bytes after each run, even when a control fails to build.
No control is a production configuration flag.

| Wrong behavior | Temporary mutation in the scratch source | Expected failure |
| --- | --- | --- |
| Restore P0 bypass | In `internal/admit/admit.go`, make `capHold` return success for `entry.Issue.Priority == record.P0` before the ceiling and signal checks. | `new-rank` detects the lower-ranked P0 escaping the full ceiling, or `limit-breach` detects its new permit or task while the queue binds with capacity free. |
| Lose permission at restart | In `internal/admit/admit.go`, clear the project's five permit columns in `cutOverRunPermits` before its store call, after the in-memory `permitCutover` guard. | `return-after-restart` rejects the lost original permit after the second boot. |
| Reuse permission after reopen | In `internal/record/store.go`, make `PutIssue` grant an admission permit automatically when `excluded.generation > issues.generation`, instead of requiring new admission. | `architect-reopen` rejects the reopened generation's implicit permit or task. |
| Skip Force authorization | In Dispatch's `route_api_v2_issues_{key}_force-start-requests+post.go`, remove the route's `OAuthScopes: routeScopeSet{model.ScopeForceStart}` requirement and remove the now-unused model import only if necessary. | `force-scope` rejects the non-403 answer or an unauthorized request, permit or task. |
| Skip Force dependency eligibility | In `internal/admit/force_start.go`, suppress the `blockers.LineWaitsOn` refusal without replacing the real request or shared execution path. | `force-ineligible` rejects a started response, a different refusal or a task for the dependent. |
| Skip Force design eligibility | In that same function, if the shared judgement excluded a child, offer that real child as a `LineQueuedRoot` anyway. | `force-ineligible` rejects the loss of the actual design-gate refusal or an unauthorized child task. |
| Require readmission at the next phase | In `internal/record/run_permit.go`, make `Continues` false for `phase.Implementing` even with a valid permit. | `return-after-restart` or `continued-transition` rejects the missing implementer task or invalidated original permission. |
| Reorder the judged line | In `internal/admit/admit.go`, reverse `promotable`'s new-run input before offering ordinary candidates, without changing Dispatch's decision. | `new-rank` rejects the ordinary winner and task order. |
| Ignore current rank | In `internal/admit/admit.go`, replace the `facts.RankCurrent && a.cap > 0` admission condition with `a.cap > 0` at both `promotable` call sites. | `rank-current`, or the switch-off barrier in `settings`, rejects a task while the real answer is still held. |

The restart control clears durable permission only on each daemon's first admission pass, not on every event.
The project already completed its one-time cutover, so that next boot cannot infer replacement permission from a phase or slot.
The source controls must compile and reach their named assertion to count as demonstrations.
A procedure in this guide is not evidence that a control ran.
