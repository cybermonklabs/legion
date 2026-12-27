# lib/job-worker-capture.sh and lib/job-worker-capture.py

Captures worker evidence for a MultiKueue-routed `pack-memory-job.sh` or `repository-cache-burst-job.sh` run before the remote copy retires.
The harness retains manager Job creation, condition and count reads, verdicts and deletion.
Direct runs and runs without a matching worker context retain their original read path.
Neither Job TTL nor pod-ephemeral storage guarantees worker-copy retention.

## Invocation and evidence

The harness finds the manager Workload by the created Job's `kueue.x-k8s.io/job-uid` label.
It passes that Workload's unique name to the collector with the selected worker context and namespace.
Each accepted pod must name the requested controller Job and carry the matching `kueue.x-k8s.io/workload` annotation.
An absent or different annotation refuses capture with a diagnostic, without a name-only fallback.
The first accepted controller UID is retained, and any conflicting observed controller UID refuses capture.
Eviction and redispatch can create a new controller UID for the same Workload, so such a run refuses rather than combines copies.
Ordinary retries under one controller remain separate attempts.

Readers open only when a container reports `running` or `terminated`.
A pod that remains present requires a successful post-termination authoritative log read.
A retired pod can use its previously captured successful stream.
Normal watch expiry reconnects, while failed reads report their status and stderr and wait at least the configured poll interval before retrying.
Final labeled manager counters preserve omitted zero fields.
Selection requires matching terminal attempt counts and newest phase, and waits until the finish deadline when observations omit a required attempt.
Attempts order by `creationTimestamp`, and timestamp ties refuse capture.
Already-retired bytes cannot be recovered.

The collector requires every expected image name and publishes every reported init and regular container image to the harness's existing digest check.
The `cache` log is authoritative for the cache harness.
Its `double` and `fetchers` readers need not exit naturally for selection, but must settle before publication and retain diagnostic failures.
Settled log files are renamed into place, without allocating a whole-log copy.

## Reader ownership

The helper requires Linux Python 3, `waitid(WNOWAIT)`, readable `/proc` and child-subreaper support.
The collector resets `SIGCHLD` to `SIG_DFL` and enables `prctl(PR_SET_CHILD_SUBREAPER, 1)` before acquiring readers.
Process discovery starts from the acquired reader PIDs and the collector's direct and adopted children.
It follows `/proc/<pid>/task/<tid>/children` across each owned process's threads, never the machine's process list.
An unreadable owned process or child list leaves settlement unproved; it does not count as absence.
It writes `unsettled` before its first acquisition.
Each reader starts a new session, while stop handlers only set a flag so acquisition is published before unwind.
An unreaped leader pins `PGID == PID` until the collector seals signaling before `wait` releases the identity.
Only descendants of this collector's own readers can be reparented to it.
Linux reparents orphans to their nearest living ancestor marked as a subreaper, not to unrelated subreapers.
This single-threaded collector alone reaps those direct children, so their PIDs remain allocated until it reaps them.
`settle_adopted` requires `waitid(P_ALL, 0, WEXITED | WNOHANG | WNOWAIT)` to report `ECHILD`.
Only after every reader and adopted descendant settles does the collector write `settled` and remove `unsettled`.
Publication follows settlement.

## Shell lifetime

`capture_start` checks FIFO setup and opens its control descriptor before launching the collector as a direct child.
The child closes its inherited write descriptor and reads control messages on stdin.
`capture_running` checks the shell's running-child table as well as the normal-exit marker, so abnormal death is not treated as live capture.
`capture_finish` sends labeled counts and terminal conditions, then retains its write descriptor through the child wait.
A signal during that wait can therefore request stop, while EOF still means the harness is gone.
A failed finish write uses stop-and-settle cleanup instead of normal finish wait.
Every harness exit calls `capture_stop` before deleting the manager Job or removing `$work`.
Missing settlement proof, including collector startup refusal or `SIGKILL`, retains the Job and `$work` for recovery.

## Tests

`//scripts/e2e/lib:job_worker_context_test` checks context selection and the split of requests between the manager and the worker.
It starts no process that outlives a call, so it runs on the build service, in CI or in an issue pod.

`//scripts/e2e/lib:job_worker_capture_evidence_test` checks invocation, image and route evidence.
`//scripts/e2e/lib:job_worker_capture_attempt_test` checks attempt accounting and authoritative log selection.
`//scripts/e2e/lib:job_worker_capture_lifetime_test` checks collector startup, death and watch lifetime.
`//scripts/e2e/lib:job_worker_capture_settlement_test` checks stop, finish and reader settlement before Job deletion.
`//scripts/e2e/lib:job_worker_capture_ownership_test` checks owned-tree discovery, group identity and refusal when process reads fail.
`//scripts/e2e/lib:job_worker_scripts_test` runs both scripts from start to end, with dry runs and refused inputs.
Its dry-run controls insert a real create into private script copies and require the dry-run assertion to reject it.
The routed cases require both create and delete on the manager.
These native tests signal and reap processes, so they run on the Linux host that starts Bazel, and never in an issue pod.
That host needs a readable `/proc`, pidfd support, child subreapers and `waitid(WNOWAIT)`.
CI has one.

Every test uses a stand-in `kubectl`.
The full scripts also use stand-ins for Git, Go and image metadata.
So no test shows how a real client, cluster or workload behaves.
