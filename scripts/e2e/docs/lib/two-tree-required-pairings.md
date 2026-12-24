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

## Continuous OLD through canonical support

`retained-old-via-support` reads only the explicit `viaSupport=true` receipt from [late-completion.sh](../late-completion.md#continuous-old-through-canonical-support).
It keeps the original row, id, source text, host, OLD build and per-project window.
Its final server is H, retained client is OLD, and `intermediateSupport` is canonical `legion-v27.6.0` at `6cece6d2631cdcae657df24b08c873a9acc6e08d`.
The independent `expectedBuilds` still binds the input slots: `server` is R, `client` is H and `old` is OLD.
Each build must also have matching actual executable/source-tree observations.
This policy does not alias any row or turn an ordinary two-boot receipt into three-boot evidence.
The existing two-boot and canonical rollback policies retain their predicates.

The reader requires exactly two isolated runs.
For OLD below contract 312 these are `old-retro-before-merge` and `old-held-merger`; for newer OLD builds they are `old-early-retro` and `old-held-merger`.
Each run must contain exactly the ordered OLD/R/H boots numbered 1/2/3.
Each boot must run its own executable and health contract and select its own native launch helpers and package manifests.
The database identity and complete migration sets must show the actual forward transitions on the same isolated store.
After R and H, the run-retro row must preserve the native ordering: false for pre-312 and true for the newer beside-merge cases.

The original OLD working claim, session, generation, incarnation, pane/shim/bridge/host identities, process start, selected package paths/hashes, pending delivery, run/entry, turn timestamps and held call id must match at both transitions.
Each held observation must still identify the native call as held.
At R and H, a separate idle tester must undergo the native stale-relaunch path, register with that boot's own build, and return its real `read_build` result from those same replacement processes.
The actual retro answer must be served by H in the retained-retro case and by OLD before the separate held-merger case starts.
The H-served merger record and stored run must bind the actual claim, generation, entry and commit.
The first owed completion must succeed, clear the owed mark and record that run/entry; the same completion must be refused `HANDOFF_ALREADY_RECORDED`, and the ended-step call at another commit must be refused `HANDOFF_NOT_CURRENT_PHASE`.
All three answers must match the captured native daemon answers and leave unrelated state unchanged.
The final release observation must still match the original OLD pane and running turn, and the ended OLD turn must then have its own native H replacement and real next-task `read_build`.

An original `expected_registration: "unknown"` remains unknown.
Neither a tag, contract number, resolution label nor `viaSupport` metadata qualifies it.
A derived execution input may select this policy only after its exact source premise and actual native policy observation qualify that original promise.
An OLD-served setup answer keeps that release's native log fields.
For example, releases whose completion log predates `took` and `started` must match the recorded core answer fields without manufacturing either newer field.
The final H-served completion and fence answers still require the existing complete native H log.
The checker enforces the recorded native trace; the original project/window qualification must still establish pod-maker annotations, floor/update/replacement behavior, restore or keep-store alternatives, paired pins, triggers and rollback windows.
An isolated tmux receipt is no proof of survival of a production pod replacement.
The checker trusts the harness's native observations and independently declared source identities; `loadedBundleSha256` remains unavailable.

### Derived negative controls

Run these controls only after an actual new three-boot receipt exists.
`PAIRINGS` names the source-qualified derived execution input, and `RECEIPTS` names the immutable native receipts.
The command first requires a real covering baseline.
It then copies that receipt in memory, removes R's actual boot separately from each subcase and changes the retained OLD session separately in each subcase.
Every derivative must earn no three-boot credit.
It writes no positive fixture, changes no original receipt and makes no matrix or production claim.

```sh
python3 - "$PAIRINGS" "$RECEIPTS" <<'PY'
import copy
import json
import runpy
import sys

reader = runpy.run_path("scripts/e2e/lib/two-tree-required-pairings.py")
with open(sys.argv[1], encoding="utf-8") as source:
    inventory = json.load(source)
with open(sys.argv[2], encoding="utf-8") as source:
    receipts = [json.loads(line) for line in source if line.strip()]
support = inventory.get("support") or {}
baselines = [
    (promise, receipt)
    for promise in inventory["promises"]
    if promise.get("expected_registration") == "retained-old-via-support"
    for receipt in receipts
    if reader["covers"](promise, receipt, support)
]
if not baselines:
    raise SystemExit("FAIL controls: no actual covering native three-boot receipt")
for promise, native in baselines:
    for run in native["runs"]:
        name = run["subcase"]
        missing = copy.deepcopy(native)
        events = missing["observations"]["events"]
        removed = [event for event in events if event.get("subcase") == name
                   and event.get("kind") == "daemon-boot"
                   and event.get("serverCommit") == native["intermediateSupport"]["commit"]]
        assert len(removed) == 1, "native baseline lacks its unique R boot"
        events.remove(removed[0])
        assert not reader["covers"](promise, missing, support), "missing R boot earned credit"
        changed = copy.deepcopy(native)
        retained = next(event for event in changed["observations"]["events"]
                        if event.get("subcase") == name and event.get("kind") == "old-held-retained")
        retained["data"]["after"]["claim"]["session"] += "-changed"
        assert not reader["covers"](promise, changed, support), "changed held OLD session earned credit"
        print(f"ok native-derived controls: {promise['id']} {name}: missing-R=not-covered changed-held=not-covered")
print(f"ok native three-boot baselines: {len(baselines)}")
PY
```

## Exit status

A receipt of the same row for another build or window covers nothing, and neither does a receipt whose builds are only declared.
A promise whose expected registration is anything else, `unknown` among them, is never covered: no observation decides it.

The command returns 0 and prints `ok required-pairings` when every promise has a covering receipt and the inventory's `unresolved` list is empty.
It returns 1 otherwise, printing `FAIL required-pairings: no exact-build/window receipt for <row> promise <id>: <source>` for each uncovered promise, `UNKNOWN required-pairings:` for each promise no observation decides and for each unresolved entry.
Unreadable files, malformed JSON and invalid inventory records return 2 with `FAIL required-pairings`.

Each row's run writes its receipt and judges no coverage, since one row cannot cover the inventory.
Run the checker once over the receipts of every row of the matrix.
