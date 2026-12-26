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
A descendant that creates another session is signaled through its pidfd, not by an unverified process-group number.
The lock remains held while descendants are discovered, signaled, reaped and finalized, including when the proxy and timeout finish before an orphan.
A successful proxy exit with a surviving descendant is a failed attempt, not successful completion.
TERM escalates to KILL after the fixed grace; a child that does not disappear keeps the lock held rather than being declared gone.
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
It uses a synthetic Unix HTTP server, the real external timeout/prlimit binaries, a tiny Bash entrypoint and owned local Python children.
Its threshold changes exist only on the explicit synthetic fixture route and can only lower mechanism caps.
Admission thresholds and one-second sampling remain fixed; synthetic availability readings are labeled fixtures, not measurements.
The outer real pod lock serializes the proof, while per-case private locks permit direct lock-lifetime observations without recursively acquiring the pod lock.

Smallest complete synthetic proof:

```bash
flock /legion/scratch/tmp/pod.lock /usr/bin/python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/guard/lifecycle_proof.py --output /legion/scratch/tmp/a54-guard-proof
```

The expected proof exit is zero only if all cases pass.
Expected artifacts include per-case argv/source manifests, raw child/timeout results, inherited limits, lock observations, rejected raced receipts and a final `results.json`.
No accepted exporter matrix runs.
The cases cover normal zero, failure 23, sampled directory crossing, directory raced success, TERM wall expiry 124, KILL wall expiry, AS allocation refusal, FSIZE signal, CORE suppression, an orphan in another session, unrelated-process survival, post-lock memory/disk refusal and raw-zero guard qualification controls.
The orphan case directly tests that the lock stays exclusive after the proxy/timeout exit while the adopted detached child ignores TERM.
The wrong-input surface command is `.../lifecycle_proof.py --not-a-mode`; it must exit 2 without creating a destination or starting children.
The proof's success pair is synthetic and can only set `synthetic_qualified`, never `qualified_corpus`.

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
