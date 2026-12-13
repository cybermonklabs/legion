# lib/two-tree-required-pairings.py

```sh
python3 scripts/e2e/lib/two-tree-required-pairings.py pairings.json receipts.jsonl
```

The checker reads only these two files.
The inventory is a JSON object with a `promises` array, whose objects each name a nonempty `row`, the promised `server` and `client` builds, the `hosts`, the `expected_registration` and the promise's `id` and `source`.
Rows retain the original promised route: `server-ref:<ref>:omp|claude`, `plugins-ref:<ref>:omp|claude`, or `rollback:<ref>:omp|claude`.
A receipt is one JSON object per line, written by [late-completion.sh](../late-completion.md) or [completion-rollback.sh](../completion-rollback.md) after a row's assertions pass.

A receipt covers a promise only when all of these hold:

- its `status` is `pass`, it names no control and its `backend` is one of the promise's hosts;

- its server and client builds have the promised commit and contract, and its `observations` (schema version 1) hold an executable the run actually ran at each of them;

- its observed events show the promise's expected policy below;

- its row is the promise's, except for the bounded canonical R/H equivalence below;

- its `resolutions` name the promise's `id` and `source` with a qualification.

The existing `accept` reader requires a `registration-outcome` reporting observed fresh acceptance.
The existing `stale-refusal-relaunch` reader requires a `stale-plugin-relaunch` naming the promised client and server contracts.
These expectations do not turn a stale refusal into acceptance or infer whether a deployment selects Kubernetes+Claude's `noPluginInstall` branch or R's `!PluginRelaunchable` keep branch.

## Canonical retained-H and R-continuation policy

`retained-h-and-r-continuation` applies only to the original `support-new-pane:` and `immediate-support-rollback:` promise families.
Their client remains the independently bound H build, and their server ref and commit must match the inventory's canonical `support.tag` and `support.commit`.
The source inventory's historical ids, rows, source/window text and image facts are not rewritten to claim that a new H pane registers on R.
A derived execution input binds H and selects this expectation for those canonical promises.
Unrelated OLD, historical, further-rollback and unknown promises keep their own expectations and qualifications.
The canonical families accept no other expectation; an old `accept` or `stale-refusal-relaunch` label cannot bypass the complete policy.

For this policy only, an exact-build/host `rollback:<support tag>:<host>` receipt may cover the matching original `server-ref:<support tag>:<host>` promise.
The receipt still needs a resolution naming that original promise's exact id and source with its decision qualification.
No other row alias is accepted.
A receipt missing any required trace cannot cover either route.

The reader requires exactly the four runs written by [completion-rollback.sh](../completion-rollback.md):

- `rollback-reapply`: the separately observed H → R → H path, normal reapplication, retained-run preservation, discarded selections still unknown and original Dispatch records preserved;

- `rollback-reviewer`: the same actual H reviewer process/session/generation and immutable selected package identity across the return to R, its R-served reviewing record for the ended review step, and one successful real handoff completion that leaves the issue accepting with its own record;

- `rollback-merger`: the same actual H merger identity, R-served merging record, actual original run/entry/commit, verifying with an owed mark and no prior receipt, its first successful completion and exact receipt, then repeat and ended-step refusals with owed/unrelated state unchanged;

- `rollback-r-continuation`: actual idle H identity, a labelled same-session re-registration probe receiving native HTTP 409 `StalePluginContract`, a native queued replacement, the separately registered R-owned replacement, and that replacement's own real record/completion followed by a queued and confirmed R reviewer start.

Each run must contain its own actual earlier H boot and R boot, with the daemon executable/health contract, R launch helpers and launch package records.
Every required R operation is bound to that run's same `subcase`, boot number, R server commit and R server PID.
The original H session, generation, incarnation, process identities, selected package paths and digests are compared separately from the R replacement.
The replacement must have a higher generation, a different incarnation and processes, and R's actual helper/plugin identity.
The R tester's successful completion must name its actual Dispatch handoff id, version and head and start the reviewer while R still serves it.
A tester that completes only after H returns does not satisfy this policy.
The native registration-refusal and stale-relaunch logs remain separate from the actual HTTP probe response and the replacement's accepted registration.
Setup acceptance under H, an R pane relabelled H or an unrelated run's event cannot satisfy these predicates.

The top-level receipt keeps `client=H` and `nextClient=R`.
Each `runs[]` entry keeps its actual final `nextClient` and package records: H for reapplication, R for the other three.
The additive event fields retain observation schema version 1.
Plugin identity remains immutable launch-selected package/path/digest evidence plus the retained processes and registered contract.
`loadedBundleSha256` remains `null`; there is no loaded-JavaScript attestation.

## Exit status

A receipt of the same row for another build or window covers nothing, and neither does a receipt whose builds are only declared.
A promise whose expected registration is anything else, `unknown` among them, is never covered: no observation decides it.

The command returns 0 and prints `ok required-pairings` when every promise has a covering receipt and the inventory's `unresolved` list is empty.
It returns 1 otherwise, printing `FAIL required-pairings: no exact-build/window receipt for <row> promise <id>: <source>` for each uncovered promise, `UNKNOWN required-pairings:` for each promise no observation decides and for each unresolved entry.
Unreadable files, malformed JSON and invalid inventory records return 2 with `FAIL required-pairings`.

Each row's run writes its receipt and judges no coverage, since one row cannot cover the inventory.
Run the checker once over the receipts of every row of the matrix.
