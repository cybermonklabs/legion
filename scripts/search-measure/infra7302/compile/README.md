# Complete caller checkpoints

`retain.sh` is the complete compile-caller payload for a disposable `RT_SECOND_ROOT` checkout at `bb35e8a1b43db43a382793eb486e8e6938fd0277`.
It requires the ordinary runner's `RT_ROOT`, `RT_STORE` and `PROOF_*` identities.
Its source belongs in the measurement checkout, separate from the destination.
The output root is `${INFRA7302_OUT:-/work/out}/compile`.
The ordinary runner still owns authentication, final artifact packing, cache work and Job cleanup.
This adapter changes neither `launch.sh` nor its defaults.

## Work and precedence

The destination must be clean before work starts.
Four phases run in order:

1. `patch-checks` checks all five `cb-hidden-rows/e-{issue,ask,message,document,comment}.patch` files and four `cb-hidden-rows/plans/controls/e-inline-{issue,ask,message,other-project}.patch` files without applying them.
   Each check keeps its two streams and exact status; a refusal stops the command immediately.
2. `vet` invokes the existing `vet.sh` with exactly `VET_SETS='cb-degraded/s2 cb-degraded/request-line cb-hidden-rows/plans control-l control-m control-e control-w code-facts'`.
   This keeps seven API vets, the separate changed-accesslog vet and the standalone code-facts vet.
   The existing placement, refusal, first-failing-set, removal, patch-reversal and final-clean-tree rules remain in `vet.sh`.
3. `code-facts-build` runs only after vet succeeds.
   It separately invokes `GOWORK=off GOFLAGS= go build -o "$out/code-facts" ./main.go` in `cb-keyword-upkeep/code-facts`.
4. `final-status` records the binary's SHA-256 and byte count and requires the destination's status to equal its initial clean status.

No Go test binary runs.
The optional replay proof is not a substitute for these vets.
Normal copy removal and patch reversal remain unchanged; they are not signal-safe, so the destination must remain disposable.
A command failure keeps its exact raw status and stops its prescribed successors.
A store failure records incomplete retention separately and does not replace the command status, skip remaining vet sets or prevent a build after successful vet.
An interrupted phase has no observed command exit or test verdict.
A watcher ownership-handshake failure is setup failure before payload release, not a store failure or native result.

## Streams and checkpoint objects

Each phase retains separate `PHASE.stdout` and `PHASE.stderr` files while forwarding both live to their respective console streams.
The two `tee -p` collectors run inside the owned command group, and the shell waits for them before reporting the phase's observed exit.
`PHASE.log` binds the shell-quoted command and records raw command and separate collector statuses.
`PHASE.exit` and `steps.tsv` record the command status, not a collector or retention replacement.
The two raw streams make no claim about cross-stream interleaving.

`checkpoint.py` supplies compile identities, an explicit evidence allowlist and the `compile/ATTEMPT/PHASE` object prefix to the shared helper pair under `shared/`.
It reuses the shared `Phase.watch`, frozen-copy, hash, receipt-last, store-outcome and owned-group cleanup implementation.
There is no second watcher or storage client.
The shared helper's receipt schema stays `cb-phase-checkpoint-v1`; the embedded identity schema is `compile-phase-identity-v1`.
The phase helper is the immutable common helper with SHA-256 `6104bc3fbd0962220ef25d64d9fa35393eacf524ec5c97a9dfaf11d2a7a53111`; the snapshot helper is `966b42ee1557e6a93423fc52e862ad5c670ad76dadad336df82515f7cfb84bd9`.
Each child waits behind the shared FIFO release gate, closes its inherited writer, and invokes neither the workload nor its stream collectors before the driver receives the exact `OWNED PGID` response and writes `RELEASE`.
Cleanup closes the gate first and retains the storage-independent owned-group stop/reap path.

Every phase attempts a START snapshot before command release and a completion snapshot after the exact observed exit and before its successor.
With successful storage, the predecessor is independently retrievable before its successor begins.
A functioning ownership watcher can acknowledge a command despite an upload failure; that does not establish successful retention.
During long phases, the watcher checks for changed allowlisted files every 60 seconds after its previous capture work.
Each capture freezes the regular-file prefix whose size was observed when opening the file.
It rejects symlinks and non-regular files, reuses unchanged payload objects within a phase and writes each receipt last.
No snapshot trims, rewrites or repairs partial final lines.
The 60-second interval is not a freshness guarantee: copying, hashing and serialized stores add time.

The allowlist includes:

- Every phase: checkpoint/source/helper/command identity, `steps.tsv`, `command.txt`, initial clean status, that phase's lifecycle/collector log, observed exit if present and its separate streams.
- Patch checks: `patch-checks.tsv` and the 18 exact per-patch stream files as they become available.
- Vet: the nine-check results, `identity.txt`, `sets.tsv` and in-flight vet streams.
- Build: build streams/status and prior `vet.exit`.
- Final status: both earlier long-command exits, binary digest/byte count and `final-status.txt`.

The binary itself, unrelated files, environment dumps, credentials and database rows are not incremental upload inputs.
The measurement commit, actual/expected destination, adapter/helper/input SHA-256 values, exact selected sets and available Job/Pod/namespace/image identities are bound into receipts.
Each attempt has a unique identity.
The runner scopes all object names to its existing store prefix.
Each store call uses the shared bound `timeout --kill-after=10s 900s RT_STORE put FILE NAME`, without helper retries.
That is at most 910 seconds per call before local scheduling or filesystem overhead, not an expected store duration or a whole-phase bound.

`durability.exit`, `checkpoints.tsv`, local receipts and separate `receipt-store.json` outcomes distinguish retention faults from command results.
A receipt's own store outcome cannot be included in its immutable bytes; its local outcome file remains separate.
No retained phase, successful storage operation or zero compiler exit establishes a runtime acceptance result.
The same verified owned-group mechanism handles trapped interruption and watcher failure, with bounded TERM/KILL observation and driver reap; it does not make normal fixture reversal signal-safe.

## Local synthetic proof

`proof-retention.py` runs the real adapter and real unchanged `vet.sh` against fake long Go commands, fake Git responses and a local immutable fake store.
The fixture copies the public measurement sources and substitutes only those external tools and the watcher's progress interval for blocked cases.
No compiler, Bazel, database, cloud tool or native Job is started.
The proof preserves its uniquely named evidence directory, console streams, observed driver exits, independently fetched objects, negative-control source hashes and ownership observations.

The adapter cases cover:

- Independent START retrieval at the first tool call in each phase and stored predecessor completion before successor work.
- The complete nine-patch selection and seven API/additional-accesslog/standalone vet census, normal removals and four reversals, separate build and final binary/status identities.
- Independently readable partial stdout, stderr, vet identity and completed `sets.tsv` rows while the next API vet remains blocked, plus live console output.
- Interruption without a fabricated vet exit and an earlier completed phase still readable afterward.
- Raw vet exit 7 distinct from payload-store exit 23 and exact store response bytes.
- START or completion receipt-store failure while the original workload and raw precedence continue unchanged.
- Patch refusal 19, standalone build failure 11 and malformed adapter invocation 64.
- Watcher failure after registration followed by driver interruption, owned descendants stopped and an unrelated process untouched.
- A bypass control that removes checkpointing from the fixture and must fail the same independent START observation; original source hashes must remain unchanged.

The shared helper's earlier TERM-ignoring, pipe-closure, refusal and cleanup-removal controls belong to that helper's own source-bound evidence.
They are not repeated by this adapter proof.

Parent-only checks, after all source writers stop and with the shared helper identity finalized:

```sh
flock /legion/scratch/tmp/pod.lock bash -n "$COMPILE/retain.sh"
flock /legion/scratch/tmp/pod.lock python3 -B -c 'import ast,pathlib,sys; [ast.parse(pathlib.Path(p).read_text(), p) for p in sys.argv[1:]]' "$COMPILE/checkpoint.py" "$COMPILE/proof-retention.py" "$COMPILE/shared/cb-totals/phase-checkpoint.py" "$COMPILE/shared/ci-step/checkpoint.py"
flock /legion/scratch/tmp/pod.lock python3 -B "$COMPILE/proof-retention.py" --case adapter --evidence-parent "$EVIDENCE"
flock /legion/scratch/tmp/pod.lock python3 -B "$COMPILE/proof-retention.py" --control bypass --evidence-parent "$EVIDENCE"
```

The standalone bypass control must return 1 with `REJECTED bypass adapter bypass has no independently retrievable START or partial streams`.
Another failure or an escaped control returns 2.
The default adapter case includes its own expected bypass rejection and returns 0 only after all cases pass.
The old blocked payload is available through `--case old-blocked --baseline-command FILE`; the accepted failing-before receipt remains separate from final-source evidence.

## Retention overhead

A normal successful run has four START and four completion captures, plus changed-file progress captures.
Each new phase starts a new payload-reuse table.
Consequently common identity files are copied/stored again at each START; they are not deduplicated across phases.
Each changed file is copied and hashed at its full observed size, not as a byte delta.
Completion must wait for any in-flight progress capture and its own serialized puts.
Earlier immutable snapshots remain locally until terminal packing and remain independently stored if a later phase fails.

A source census without progress captures gives 69 payload puts plus eight receipt puts, or 77 serialized puts.
The four START/completion subtotals are 7/25 for patch checks, 7/8 for vet, 7/6 for build and 8/9 for final status, each including its receipt.
These counts assume all nine patches, all phases, both streams and all identity/status outputs exist, with no store refusal or extra capture.
A vet progress capture adds up to four puts for changed identity, sets and two streams plus its receipt, usually fewer when only some files change.
Other changed allowlisted files can add puts too.
The final gated-registration protocol adds no checkpoint payload files: its FIFO and temporary directory are unlinked before the child forks.
Four gate-creation/open/removal sequences, ownership-validation scans and `running`/`OWNED`/`RELEASE` exchanges add unmeasured local work.

If a stream grows at rate R for duration T and is captured every effective interval I, its retained prefix bytes can approach R*T*T/(2*I), in addition to the live file and the completion prefix.
That is a source-derived growth model, not a measurement.
All immutable copies, remote prefixes, receipt JSON, original logs, two source checkouts, module/build caches, code-facts binary and terminal archive can overlap on disk.
The complete-work scheduling forecast must include those copies/hashes/stores and ordinary runner setup, all seven API vets, accesslog, four reversal cycles, standalone vet/build, cache work, final packing/upload and cleanup.
Neither a per-store bound nor a previous command's midpoint proves the complete work fits the unchanged 5400-second deadline or 48-GiB work disk.
