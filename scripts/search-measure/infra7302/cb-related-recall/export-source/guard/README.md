# Bounded export guard

This directory prepares a supervisor and an owned synthetic lifecycle proof.
Source preparation is not a runtime pass or authorization for a live export.
A separate decision must authorize each live attempt.
The exporter, its helper and the accepted exporter proof remain separate and unchanged.

## Envelope and ownership

Production uses the fixed project `INFRA`, fixed staged exporter/helper identities, `/legion/scratch/tmp/pod.lock` and a new mode-700 directory on that volume.
Ordinary launch has no threshold, command, project, environment or lock override.
The supervisor takes the lock without waiting, then reads current cgroup headroom and volume availability.
It starts nothing and creates no run directory unless memory headroom is at least 8 GiB and available volume space is at least 15 GiB.
A missing finite visible memory cgroup or missing Linux ownership facility refuses admission.
Ancestor cgroup headroom is included where visible; host `MemAvailable` is not a substitute for pod headroom.
The existing launcher pod memory guard is neither disabled nor changed.

The exact external envelope is `/usr/bin/timeout --signal=TERM --kill-after=5s 10800s`.
Neither foreground nor preserve-status mode is used.
The proxy inherits the supervisor's real environment unchanged.
Only the bounded child receives the empty-environment allowlist, private `CURL_HOME/.curlrc` Unix-socket route, dummy host and fixed dummy token file.
The exporter and its descendants inherit soft and hard AS 1,073,741,824 bytes, FSIZE 2,147,483,648 bytes and CORE 0 through `/usr/bin/prlimit`.
The Python wait-status recorder and independent census are also inside those limits and the outer wall.
The proxy remains outside the child's AS limit.
Per-process AS is not an aggregate RSS bound.
The proxy permits reads and idempotent comment POSTs; it does not enforce GET-only behavior.

The supervisor is a dedicated Linux child subreaper with no prior children.
The external timeout starts one new session and owned process group.
The supervisor retains the timeout leader as an unreaped child while descendants remain, so that group identity cannot be reused before signaling ends.
It discovers only its own descendant tree through procfs, including adopted orphans.
Procfs child entries can be nonleader task IDs rather than process IDs.
Discovery reads each task's `Pid`/`Tgid`, verifies the same-start task under `/proc/<tgid>/task/<tid>`, and pins the owning process leader through its pidfd before accepting thread coverage.
Parent/group and thread-group identities must still match after acquisition; missing or contradictory evidence remains unverified.
It neither treats a live nonleader thread as an exited process nor demands a separate process pidfd for each thread.
Each thread group's children are enumerated once per breadth-first pass, across all its tasks, so children forked by nonleader threads are still discovered.
A descendant that creates another session is signaled through its pidfd, not by an unverified process-group number.
If pidfd acquisition fails, only an observed same-identity exit state, a changed start time, or both procfs absence and a signal-zero ESRCH probe verify that the original identity ended.
ENOENT or ESRCH from `pidfd_open` alone does not prove exit.
A verified ordinary exit-before-track remains eligible for normal completion.
A still-live identity without a pidfd, or an identity whose liveness cannot be verified, refuses qualification with `ownership-unverified`.
Unpinned identities remain in teardown accounting until their end is verified.
The supervisor can also signal a verified direct child by its reserved numeric PID because it has no concurrent reaper; it never uses that path for a deeper descendant or a replacement identity.
The lock remains held while descendants are discovered, signaled, reaped and finalized, including when the proxy and timeout finish before an orphan.
A successful proxy exit with a surviving descendant is a failed attempt, not successful completion.
TERM escalates to KILL after the fixed grace; KILL is repeated while children remain so a process forked during termination is not missed.
A child that does not disappear keeps the lock held rather than being declared gone.
A discovery failure during teardown is retained and retried, not treated as an empty child list.
Receipt refusal finalization follows verified teardown; persistent inaccessible ownership evidence keeps the lock held instead of fabricating completion.
External SIGKILL of the supervisor, inaccessible procfs, kernel failure, adversarial processes that transfer private file descriptors outside the tree and uninterruptible kernel I/O are not guarantees supplied by this user-space supervisor.

Once per second, the directory observer walks only the new private run directory, without following symlinks.
It counts each inode once, charging the larger of logical size and allocated blocks.
A final sample also rejects a child that exits between regular samples.
At or above 8 GiB, the guard stops the owned run and retains a failure reason.
This bound is sampled, not a filesystem quota, and writes can overshoot it between samples.
Files removed before a sample are not a retained-byte measurement.
The observer does not scan an entire shared volume or sample unrelated process memory.

## Completion and retained evidence

`launch.json` contains exact argv, source/tool identities, environment allowlist and thresholds without real environment values.
Child and proxy stdout/stderr are discarded rather than copied into observer logs, so response bodies and credentials cannot become guard output.
The wrapper prints only metadata.
`child-result.json` retains the original exporter wait returncode when the recorder survives long enough to observe it.
A signal wait returncode is negative, such as `-25` for SIGXFSZ.
`guard-result.json` retains the original timeout wait returncode separately from `guard_reason` and `wrapper_exit`.
A killed timeout can be `-9` in the raw wait record while its shell-compatible wrapper exit is `137`.
A child or timeout raw nonzero status is not replaced with a guard-specific status.
If the raw timeout exit is zero but the guard refuses the run, only the wrapper exit becomes `70`; raw zero remains recorded.
A timeout that kills the recorder can leave the exporter raw exit unknown (`null`), never invented.
The `ownership` object retains ended/raced identity evidence (`pid`, procfs `start`, parent/group, classification, exit basis, pidfd errno and supervision/teardown phase), unverified identities and errno categories, unresolved identities, adopted reap count and discovery/teardown errors.
`supervisor_error` records the initiating exception type and errno, a source-defined operation and a bounded `site`, separately from both raw wait statuses and the guard reason.
The handler snapshots these plain values before teardown; later discovery, signaling or finalization errors remain in the existing ownership error records and cannot replace the initiating attribution.
The operation is one of `OwnedRun.__init__`, `OwnedRun.discover`, `time.monotonic`, `OwnedRun.raw_exit`, `directory_size`, `supervision`, `OwnedRun.remaining`, `OwnedRun.ownership_failed`, `OwnedRun.signal_owned`, `OwnedRun.drained`, `OwnedRun.finish`, `OwnedRun.evidence` or `time.sleep`.
It names the active supervisor operation, not an inferred cause inside the called function.
The site contains only `function` and integer `line` from the deepest allowed frame in the initiating exception's own traceback.
An unknown site is exactly `{"function": null, "line": null}`.
The allowlist pins the original code objects and module globals, not a frame's claimed filename or function name: `directory_size`, `read_process_stat`, `process_stat`, `process_tgid`, `children_of`, `run_attempt`, and `OwnedRun.__init__`, `note_error`, `ended_basis`, `note_ended`, `note_pending`, `thread_owner`, `track`, `current`, `reap_adopted`, `discover`, `remaining`, `drained`, `ownership_failed`, `raw_exit`, `signal_owned`, `evidence` and `finish` (each method identifier includes `OwnedRun.`).
Nested comprehension/generator code, fixture replacements and foreign functions are not allowed frames.
No exception message, source text, filename, chain, frame object, local/global value or procfs content is serialized by this projection.
The exact guard, fixture and README hashes remain in the existing `launch.json` source identities and in the proof's before/after identity comparison; a site line is meaningful only with that guard identity.
A `process_tgid` identity refusal, including an integer-parser `ValueError`, also adds `supervisor_error.identity_refusal` with exactly four fixed-label fields:

| Field | Meaning and allowed values |
| --- | --- |
| `pid_class` | `missing` if the parsed identity has no `Pid`, `match` if it equals the requested task, otherwise `mismatch`. |
| `tgid_class` | The `Tgid` is `missing`, `positive`, `zero`, `negative` or `nonnumeric`. |
| `caller` | The nearest pinned guard frame calling `process_tgid`: `OwnedRun.track`, `OwnedRun.thread_owner` or `OwnedRun.reap_adopted`; any other caller is `unknown`. |
| `phase` | The initiating owned-run phase, `supervision` or `teardown`, snapshotted before handler-driven teardown. |

The refusal condition still rejects a missing or mismatched `Pid`, or a missing/nonpositive `Tgid`.
Integer conversion still raises its original `ValueError` for a nonnumeric field.
Both operands are classified, including when more than one is defective; the valid `match`/`positive` pair is never a refusal diagnostic.
The error keeps its original type and message, but the message is not serialized.
The projection requires the original `process_tgid` code object and module globals at the end of the exception's own traceback.
Fixture and foreign frames cannot supply an allowed caller or origin.
An unapproved caller, including `OwnedRun.signal_owned`, is reported as `unknown`, never as an approved caller.
An unknown caller or malformed diagnostic cannot authorize qualification; the original refusal and no-exporter qualification checks remain unchanged.
The exception carries only fixed operand labels, not raw identity values.
Disappeared status reads and unrelated failures do not acquire this field.
Discovery and teardown errors recorded by `OwnedRun.note_error` keep their existing shape; they cannot replace the initiating `supervisor_error`.
The new field adds no PID, TID, TGID, raw procfs text, message, exception chain, traceback, local or environment data.

`ownership.threads` records verified nonleader membership with task ID/start, owning TGID/start, parent/group, phase and `thread-covered-by-owned-pidfd` classification.

Qualification requires observed timeout and exporter zero exits, no guard reason, the matching source identities, a complete adjacent receipt, exact corpus bytes/hash and an independent issue/pair/direction census.
The bounded child performs the census before it exits.
The parent compares the resulting publication identities again only after all owned children end.
Every guard stop or other refusal keeps `qualified_corpus: false`, even with raw exit zero and complete success metadata.
The wrapper moves any refused adjacent receipt to `rejected-receipt.json` after teardown, preventing receipt-only consumers from accepting a raced success.
The corpus and refused receipt remain private evidence, not a qualified pair.
Storage, create-only upload/read-back, database load, census/baseline and recall scoring remain separate held stages.

## Commands

All commands below are for a parent to run after source review; none is an observed result of source preparation.
Use a fresh proof destination.
The proof obtains no credentials and never launches the installed real proxy or accepted exporter.
The existing lifecycle selections use a synthetic Unix HTTP server, the real external timeout/prlimit binaries, a tiny Bash entrypoint and owned local Python children.
The separately selected identity fixture below starts no HTTP server, socket transport, exporter or corpus.
Threshold changes exist only on explicit synthetic fixture routes and can only lower mechanism caps.
Admission thresholds and one-second sampling remain fixed; synthetic availability readings are labeled fixtures, not measurements.
The outer real pod lock serializes the proof, while per-case private locks permit direct lock-lifetime observations without recursively acquiring the pod lock.

Complete synthetic proof — parent command, NOT RUN:

```bash
flock /legion/scratch/tmp/pod.lock /usr/bin/python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/lifecycle_proof.py --output /legion/scratch/tmp/g321-life
```

The expected proof exit is zero only if all cases pass.
Expected artifacts include per-case argv/source manifests, raw child/timeout results, inherited limits, lock observations, rejected raced receipts and a final `results.json`.
No accepted exporter matrix runs.
The 13 existing attempt cases and their assertions are retained: normal zero, failure 23, sampled directory crossing, directory raced success, a directory crossing with exporter and timeout zero exits, TERM wall expiry 124, KILL wall expiry, AS allocation refusal, FSIZE signal, CORE suppression, an orphan in another session, and post-lock memory/disk refusal.
Eight ownership cases bring the complete inventory to 21:

| Case | Required behavior |
| --- | --- |
| `pidfd-exit-before-track` | A real owned descendant passes the discovery/stat barrier, exits and is reaped before the real pidfd syscall; retain the syscall errno and verified-ended identity; preserve normal timeout/exporter/wrapper zeros and synthetic qualification. |
| `pidfd-enoent-ended` | The same real exit barrier with explicit ENOENT injection; independently verify absence plus ESRCH; preserve normal zero qualification. |
| `pidfd-enoent-live` | ENOENT on a real live descendant must record `live-without-pidfd`, refuse qualification, drain it and reject the matching receipt. |
| `pidfd-permission-live` | EPERM on a real live descendant must retain the permission category and refuse rather than treat it as exit. |
| `pidfd-enoent-unknown` | ENOENT plus an unavailable stat for a real live descendant must remain `liveness-or-identity-unknown`; a successful signal-zero existence probe must not be accepted as exit. |
| `pidfd-facility-live` | ENOSYS on a real live descendant must retain the facility category and refuse. |
| `pidfd-teardown-exit` | An injected supervisor exception enters teardown while the racer is armed; rediscovery releases/reaps that real child before injected ENOENT; retain teardown-phase ended evidence and finalize the original refusal. |
| `pidfd-teardown-discovery-error` | Add one discovery exception after that teardown race; retain the exception, rediscover again and complete refusal/receipt finalization only after children end. |

The ownership fixture blocks the supervisor's observer while it arms the real child, so discovery cannot acquire its pidfd before the barrier is ready.
Fault injection and independent WNOWAIT observation of the real leader exit exist only in the proof process, not as production overrides.
Each ownership case compares raw timeout exit with the independently observed real wait status and exporter exit with the retained recorder result; an unobserved exporter status must stay `null`.
Each ownership case also publishes the real synthetic proxy server thread's native TID and deterministically includes it in the owned parent's discovered children, covering systems that enumerate tasks as children.
The case requires that real nonleader thread to be covered by its verified owning-process pidfd before the separately armed racer can exit.
All non-target process pidfd calls still use the real syscall; unexpected errors retain PID, errno, stat and `Pid`/`Tgid`/`PPid` in case-level `natural-pidfd-errors.json`.
No natural live process capability failure is waived to reach the intended fault barrier.
The zero-exit directory case retains an over-limit payload and a matching complete receipt, then requires a nonzero wrapper exit with both raw zero exits unchanged.
It catches a directory crossing observed during teardown or in the final sample without requiring a long-running child.
Every started case checks inherited limits in both the exporter and its descendant, the private curl route, proxy-only environment, final lock release, and the death of the proxy, exporter and recorded descendants.
An unrelated process in another group must survive every case.
The orphan case directly tests that the lock stays exclusive after the proxy/timeout exit while the adopted detached child ignores TERM.
The raw-zero qualification controls separately reject directory-limit, wall-expiry, descendants-after-exit and observer-error reasons against the normal case's complete matching synthetic publication.
The proof also checks manifest-only rendering, refusal of production threshold overrides and wrong-input exit 2.
The wrong-input surface command is `.../lifecycle_proof.py --not-a-mode`; it must exit 2 without creating a destination or starting children.
The proof's success pair is synthetic and can only set `synthetic_qualified`, never `qualified_corpus`.

Smallest direct owned-process regression — parent command, NOT RUN:

```bash
flock /legion/scratch/tmp/pod.lock /usr/bin/python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/lifecycle_proof.py --case pidfd-enoent-ended --output /legion/scratch/tmp/g321-direct
```

The real syscall variant uses `--case pidfd-exit-before-track` with another fresh destination.
`--ownership-only --output /legion/scratch/tmp/g321-own` selects all eight ownership cases while retaining wrong-input, render-only, production-override, source-identity and unrelated-process controls.
Only a complete invocation exercises all 13 existing cases and the normal case's four raw-zero qualification controls.
No command may overwrite `/legion/scratch/tmp/a54-guard-proof` or `/legion/scratch/tmp/a54-guard-parent-proof`; their original failed attempt remains read-only evidence.

### Selected thread-rejection evidence

The two thread-rejection cases are separate selections, not additions to the default 21-case invocation.
The accepted 21-case evidence remains bound to its original source hashes; changing this fixture does not reattest that run.
Do not repeat the 21-case lifecycle or accepted 34-case exporter composite for this extension.

| Selected case | Fault and required refusal |
| --- | --- |
| `thread-membership-rejected` | A real nonleader proxy thread's first membership-path stat in each live ownership call reports its real start plus one; all other fields and the second read remain real. Its owner is first pinned through the real pidfd syscall. The thread must remain unverified with no covered-thread record. |
| `thread-owner-pin-rejected` | The real proxy owner's pidfd acquisition raises EPERM before its first pin, including the acquisition called inside `thread_owner`. There is no cached descriptor at arming, before/after the ownership call, or at any acquisition. Both the live owner and affected thread must retain unverified evidence. |

The first discovery waits for the synthetic exporter to publish its complete matching pair and readiness marker, so it cannot refuse before the receipt or target thread exists.
The proxy thread and every non-target procfs identity/pidfd remain real.
Both cases reuse wall 8 seconds, KILL grace 0.3 seconds, one-second sampling, existing per-case 15-second proof wait plus 8-second termination wait, inherited limits, transport, process-death, lock and unrelated-process controls.
They require nonzero/no qualification, matching rejected receipt, exact observed leader/exporter/raw-wrapper mapping and saved final outcome.

Parent-only selected cases and controls — NOT RUN:

```bash
flock /legion/scratch/tmp/pod.lock /usr/bin/python3 -B -c 'import ast,pathlib; p=pathlib.Path("/legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/lifecycle_proof.py"); ast.parse(p.read_text(),filename=str(p))'
flock /legion/scratch/tmp/pod.lock /usr/bin/python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/lifecycle_proof.py --thread-rejection-only --output /legion/scratch/tmp/g321-threads
flock /legion/scratch/tmp/pod.lock /usr/bin/python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/lifecycle_proof.py --thread-rejection-control thread-membership-rejected --output /legion/scratch/tmp/g321-member
flock /legion/scratch/tmp/pod.lock /usr/bin/python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/lifecycle_proof.py --thread-rejection-control thread-owner-pin-rejected --output /legion/scratch/tmp/g321-pin
```

The syntax command and two-case selection are expected to exit 0.
Each control is expected to exit 1 with `error_type: AssertionError` and exactly `thread-membership-rejection-bypassed` or `thread-owner-pin-rejection-bypassed`, respectively.
Any other nonzero result does not establish fault sensitivity.
The controls compile an in-memory copy of the current `thread_owner`, disabling only the first membership refusal or second owner-pin refusal condition for the targeted live call.
They change no production file, fake no successful pidfd, and use the same case assertions.
The membership fault affects only its first read, so bypassing that specific check reaches real successful pin/membership verification rather than merely failing a later duplicate check.
The owner-pin control must detect incorrect thread coverage even if the owner's independently retained EPERM still refuses the run.
All shared lifetime, raw-status, source-identity and unrelated-process checks run before the expected specific control assertion.

Case-level `thread-rejection-fault.json` records real/altered membership observations, owner acquisition attempts and cache state, calls from inside `thread_owner`, actual returns and successful-open count.
`thread-rejection-control.json` identifies the in-memory condition disabled by a control.
`thread-rejection-check.json` records specific rejection/bypass detection and raw/lifetime observations before any expected assertion failure.
Selected `results.json` records its explicit selection, `retained_21_reattested: false` and `accepted_exporter_matrix_executed: false`.
Use a fresh destination for each command and retain complete stdout, stderr and real exit codes, including expected control exit 1.
An individual new case can also be selected with `--case <thread-case> --output <fresh-destination>`.

### Selected supervisor-attribution proof

`--attribution-only` selects only the existing `pidfd-teardown-exit` and `pidfd-teardown-discovery-error` cases.
It adds no default case and does not reattest the retained 21-case lifecycle or accepted exporter composite evidence.
The original failed guard identity `ada2b9f0d36285b244f3229c7bff71d82af3b58aafb6208547c1a51d0cc178b0` and consumed `run.41_puawi` receipts remain separate, unchanged evidence.
The new diagnostics neither reconstruct nor repair that attempt's unproved `ValueError`.

Both cases retain the real owned racer, thread coverage, ended-identity evidence, raw leader/exporter/wrapper comparisons, refused publication, descendant drain, lock finalization, inherited limits and unrelated-process assertions.
The expected initiating operation is `directory_size`; the expected site is `run_attempt` at its `directory_size(root)` call, whose exact line is derived independently from the current guard AST.
The fixture's deeper `measure` frame is excluded.
The discovery-error case then raises a different teardown `RuntimeError` and requires the original `ValueError`, operation and site to survive unchanged.
Exception messages and locals carry a synthetic sentinel that must be absent from metadata and captured stdout/stderr.
Additional projection checks within these same selections call the real `process_stat`/`read_process_stat` stack with synthetic text, require its deepest `read_process_stat` frame, and require an unknown site for a foreign function compiled with the guard filename, function name and module globals.
They retain no message or traceback object.

Parent-only selected proof and sensitivity controls — NOT RUN:

```bash
flock /legion/scratch/tmp/pod.lock /usr/bin/python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/lifecycle_proof.py --attribution-only --output /legion/scratch/tmp/g321-attr
flock /legion/scratch/tmp/pod.lock /usr/bin/python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/lifecycle_proof.py --attribution-control missing-site --output /legion/scratch/tmp/g321-am
flock /legion/scratch/tmp/pod.lock /usr/bin/python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/lifecycle_proof.py --attribution-control wrong-line --output /legion/scratch/tmp/g321-aw
```

Use new immediate-child destinations if any named destination already exists; never reuse an attempt directory.
The selected proof is expected to exit 0.
The controls each select only `pidfd-teardown-exit` and alter an in-memory copy of the production projection, never a source file.
`missing-site` disables frame acceptance and is expected to exit 1 with `error_type: AssertionError` and exactly `attribution-initiating-site-missing`.
`wrong-line` increments only the selected traceback line and is expected to exit 1 with `error_type: AssertionError` and exactly `attribution-initiating-site-wrong`.
Any different nonzero exit is not attribution sensitivity evidence.
The controls run all shared raw-status, refusal, lifecycle, unrelated-process, source-identity and sentinel-leakage checks before the specific attribution assertion.
Case-level `attribution-check.json` records expected and observed attribution plus the shared lifecycle/raw observations before the expected control assertion.
Successful cases also write `attribution-projection-check.json` for deepest-frame and unknown-site controls.
Each control writes `attribution-control.json` with its mutation and `production_file_changed: false`.
The selected `results.json` names its explicit selection and retains `retained_21_reattested: false` and `accepted_exporter_matrix_executed: false`.
Retain the full command, stdout, stderr and actual exit for each invocation, including expected control exit 1.

These commands keep wall 8 seconds, KILL grace 0.3 seconds, one-second sampling, the existing per-case 15-second wait and 8-second termination wait, all inherited limits and the outer pod lock.
No full lifecycle suite, exporter composite, live proxy/export, credential access or private corpus read is part of these selections.

### Selected local procfs identity diagnosis

`--identity-only` selects 14 local diagnostic cases and no retained lifecycle or exporter matrix.
The current guard adds fixed operand, allowlisted caller and phase labels to its existing identity-refusal errors, including the integer-parser failure.
The fixture compares the complete actual source identities before, in each attempt's `launch.json`, and afterward; it does not pin the guard to an earlier unchanged-source hash.
This diagnostic change preserves the refusal and does not qualify a corpus.
The consumed plan313 attempt remains failed and unqualified; neither injected inconsistencies nor a consistent local run establish its cause.

Each case uses the existing isolated `run_attempt` supervisor, which enables subreaping before it starts any children.
The real timeout leads a thread-free local launcher and one owned Python helper with exactly one worker thread.
The launcher reuses the manifest's empty environment and production `prlimit` prefix for that helper, without starting the proxy server, recorder, exporter or census.
The adopted-exit cases let the launcher exit after readiness; the real helper is then adopted and reaped by `OwnedRun`.
All other cases retain the launcher until its helper exits.

Three owned FIFOs carry ready, thread-release, process-release and exit acknowledgements.
They live in a fresh mode-700 `/tmp/a59-identity-*` directory because the issue volume's mount disables FIFO opens.
Only that directory and its three exact paths are removed after the attempt's verified drain.
The helper's native TID must differ from its PID.
The fixture checks its real membership-path stat against its top-level stat, then deterministically adds that real thread to its current parent's child enumeration.
Real `OwnedRun.discover`, process pidfds, membership checks, start-time checks and adopted reaping remain in use.
No successful pidfd, stat identity, exit or wait status is fabricated.

| Case | Selected owned status boundary |
| --- | --- |
| `identity-valid` | Real leader and nonleader reads through `track` and both `thread_owner` checks; require verified thread coverage. |
| `identity-pid-missing` | Remove only `Pid` at the thread's `track` read. |
| `identity-pid-mismatch` | Change only `Pid` at that boundary; the requested task stays real and alive. |
| `identity-tgid-missing` | Remove only `Tgid` at that boundary. |
| `identity-tgid-zero` | Set only `Tgid` to zero at that boundary. |
| `identity-tgid-negative` | Set only `Tgid` to a negative value at that boundary. |
| `identity-status-disappeared` | Raise one test-only status-read ENOENT for that live task; require fail-closed unverified ownership, not a fabricated end. |
| `identity-nonnumeric` | Substitute one nonnumeric `Tgid`; require the original integer-parser `ValueError` and site plus the fixed `nonnumeric` classification. |
| `identity-owner-refusal` | Mismatched `Pid` at `thread_owner`'s real owning-leader status read. |
| `identity-member-refusal` | Mismatched `Pid` at `thread_owner`'s post-pin member status read. |
| `identity-adopted-valid` | Real status and independent WNOWAIT observation before the real adopted-helper reap. |
| `identity-adopted-refusal` | One mismatched `Pid` at that adopted-exit boundary; teardown must still verify and reap the real exit. |
| `identity-thread-exit` | Release the worker after the real candidate stat and before its status read, acknowledge through the pipe, then read real procfs once. |
| `identity-process-exit` | Release the helper at the corresponding leader stat/status boundary, acknowledge through the pipe, then read real procfs once. |

All nine injected refusals, including the integer-parser failure, require `supervisor_error.identity_refusal` in phase `supervision`.

| Cases | `pid_class` | `tgid_class` | `caller` |
| --- | --- | --- | --- |
| `identity-pid-missing` | `missing` | `positive` | `OwnedRun.track` |
| `identity-pid-mismatch` | `mismatch` | `positive` | `OwnedRun.track` |
| `identity-tgid-missing` | `match` | `missing` | `OwnedRun.track` |
| `identity-tgid-zero` | `match` | `zero` | `OwnedRun.track` |
| `identity-tgid-negative` | `match` | `negative` | `OwnedRun.track` |
| `identity-nonnumeric` | `match` | `nonnumeric` | `OwnedRun.track` |
| `identity-owner-refusal`, `identity-member-refusal` | `mismatch` | `positive` | `OwnedRun.thread_owner` |
| `identity-adopted-refusal` | `mismatch` | `positive` | `OwnedRun.reap_adopted` |

The nonnumeric case must retain its integer-parser site and actual operand/caller classification without serializing the rejected string.
The fixture distinguishes a bypassed refusal from a missing or malformed diagnostic, wrong operand classification, wrong caller or wrong phase.
The valid case also checks that a foreign caller is reported as `unknown` and malformed operand labels are omitted, without replacing the refusal.

Status substitution applies once, only to the selected owned PID/TID, caller and status path.
Every other identity and read remains real.
The injected text is never retained.
The diagnostic retains only fixed caller/role/source/phase/branch labels, requested-identity match/mismatch, field missing/zero/negative/positive/nonnumeric classes, bounded read counts and verified-ended/pending classifications.
Duplicate fields, multiple simultaneous defects, an unexpected positive TGID or an unknown caller refuse ambiguity.
The real guard's existing owned-identity and raw-wait evidence remains separate.
No full status text, exception message, traceback, local, environment value, credential or unrelated process data is added to diagnostic metadata.

Natural release uses one finite event-synchronized observation per role, not a churn loop.
A valid read, disappearance, or observed inconsistency is reported as its own branch.
`identity-check.json` always states `original_attempt_cause: inconclusive`.
`natural_inconsistency_observed: false` means that this local observation did not reproduce an inconsistent read; it does not rule one out in the consumed attempt.
An injected inconsistency proves only the selected branch's behavior.

The cases retain wall 8 seconds, KILL grace 0.3 seconds, one-second directory sampling, proof wait 15 seconds and termination wait 8 seconds.
The helper and worker inherit AS 1,073,741,824 bytes, FSIZE 2,147,483,648 bytes and CORE 0; both soft and hard limits are checked.
The real timeout leader stays unreaped until signaling and verified drain end.
The attempt lock stays held through finalization, is checked released afterward, and the unrelated process must survive.
Independent WNOWAIT leader observation must match the original raw timeout wait; the exporter status must stay `null` because no exporter ran.
No corpus exists, so every case must remain unqualified even when the raw timeout is zero.

Proof destinations must leave the full per-case `run.*/d.sock` path within the existing 107-byte Unix socket guard, even on the no-socket identity route.
The short immediate-child names below leave room for the longest selected case; choose another equally short fresh name if one exists.
Parent-only syntax, production render, selected fixture and sensitivity controls — NOT RUN:

```bash
flock /legion/scratch/tmp/pod.lock /usr/bin/python3 -B -c 'import ast,pathlib,sys; [ast.parse(pathlib.Path(p).read_text(), filename=p) for p in sys.argv[1:]]' /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/export_guard.py /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/lifecycle_proof.py
flock /legion/scratch/tmp/pod.lock /usr/bin/python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/export_guard.py render
flock /legion/scratch/tmp/pod.lock /usr/bin/python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/lifecycle_proof.py --identity-only --output /legion/scratch/tmp/g321-id
flock /legion/scratch/tmp/pod.lock /usr/bin/python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/lifecycle_proof.py --identity-refusal-control --output /legion/scratch/tmp/g321-safe
flock /legion/scratch/tmp/pod.lock /usr/bin/python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/lifecycle_proof.py --identity-diagnostic-control missing --output /legion/scratch/tmp/g321-miss
flock /legion/scratch/tmp/pod.lock /usr/bin/python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/lifecycle_proof.py --identity-diagnostic-control malformed --output /legion/scratch/tmp/g321-form
flock /legion/scratch/tmp/pod.lock /usr/bin/python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/lifecycle_proof.py --identity-diagnostic-control wrong-operand --output /legion/scratch/tmp/g321-op
flock /legion/scratch/tmp/pod.lock /usr/bin/python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/lifecycle_proof.py --identity-diagnostic-control wrong-caller --output /legion/scratch/tmp/g321-call
flock /legion/scratch/tmp/pod.lock /usr/bin/python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/lifecycle_proof.py --identity-diagnostic-control wrong-phase --output /legion/scratch/tmp/g321-phase
```

Run serially after writers stop and use fresh immediate-child destinations.
Expected, not observed: syntax and render exit 0; the selected fixture exits 0 with `cases: 14`, `mode: synthetic-only` and `status: pass`.
The refusal-bypass control selects only `identity-pid-mismatch`.
It compiles an in-memory copy of `process_tgid` with only its explicit identity-refusal condition disabled for that selected call.
All nonselected calls still use the original function and all production bytes stay unchanged.
After shared raw-status, drain, lock, inherited-limit, source-identity and unrelated-survival checks, it must exit 1 with exactly:

```json
{"error": "identity-refusal-bypassed", "error_type": "AssertionError", "status": "fail"}
```

Any other nonzero result is not fault-sensitivity evidence.
`identity-check.json` must retain `identity_safety_observed: false` and `control_failure: identity-refusal-bypassed`.
The five `--identity-diagnostic-control` selections preserve the real refusal and mutate only an in-memory copy of its operand classifier or projection.
Each is expected to exit 1 with `error_type: AssertionError` and exactly the following `error`:

| Control | Selected case | Mutation | Required error |
| --- | --- | --- | --- |
| `missing` | `identity-pid-mismatch` | Omit the identity diagnostic. | `identity-diagnostic-missing` |
| `malformed` | `identity-pid-mismatch` | Replace the diagnostic object with an empty object. | `identity-diagnostic-fields-differ` |
| `wrong-operand` | `identity-tgid-zero` | Classify zero `Tgid` as negative. | `identity-diagnostic-operand-wrong` |
| `wrong-caller` | `identity-owner-refusal` | Report `OwnedRun.track` instead of `OwnedRun.thread_owner`. | `identity-diagnostic-caller-wrong` |
| `wrong-phase` | `identity-pid-mismatch` | Report `teardown` instead of `supervision`. | `identity-diagnostic-phase-wrong` |

These controls must retain `identity_safety_observed: true`, `identity_diagnostic_observed: false` and the matching `control_failure`.
The same shared raw-status, drain, lock, inherited-limit, complete source-identity, unrelated-survival and sentinel-leakage checks run before every specific control assertion.
`identity-check.json` records expected/observed fixed-label diagnostics and the complete actual source identities, including on the expected control failure.
`identity-diagnostic-control.json` names the in-memory mutation and records `production_file_changed: false`.
Any other nonzero result does not establish diagnostic sensitivity.

Successful selections write `results.json` with the explicit case names, `retained_21_reattested: false` and `accepted_exporter_matrix_executed: false`.
Individual cases remain selectable with `--case <identity-case>`.
Existing default, ownership, thread-rejection and attribution selections are unchanged.
Retain exact commands, complete stdout/stderr and original exit codes for independent assessment.
Do not run the original 21-case lifecycle or 34-case exporter composite for this extension.

Source checks, separate from lifecycle execution and still serialized:

```bash
flock /legion/scratch/tmp/pod.lock /usr/bin/python3 -B -c 'import ast,pathlib,sys; [ast.parse(pathlib.Path(p).read_text(), filename=p) for p in sys.argv[1:]]' /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/export_guard.py /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/lifecycle_proof.py
flock /legion/scratch/tmp/pod.lock /usr/bin/bash -n /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/synthetic-exporter.sh
```

Source/argv rendering reads and hashes files only; it takes no lock, creates no attempt and starts no subprocess:

```bash
/usr/bin/python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/export_guard.py render
```

The rendered `run.RENDER-ONLY` root is a non-created illustrative path.
An actual admitted run chooses a fresh directory and writes its exact concrete argv there before starting timeout.
A later authorized live invocation is the following command, not an instruction to execute it now:

```bash
/usr/bin/python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/export_guard.py run --authorized-live-attempt
```

Do not put an external flock around the live invocation: the supervisor owns `pod.lock` itself.
The flag records deliberate operator invocation, not an approval system or a substitute for the later authorization.
No successful synthetic result proves production memory use, export completion time, corpus completeness on private data or recall.
