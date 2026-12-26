# answer-runner-kind.sh

- `answer-runner-kind.sh`

  four stopped Oh My Pi sessions answer in a native sidecar under 4Gi on a throwaway kind cluster.
  An out-of-memory kill restarts that sidecar alone. The daemon sends questions with no child-exit frame to the controller and answers on a separate claim.

```sh
gh workflow run e2e.yaml --ref <branch> -f script=answer-runner-kind.sh
bash scripts/e2e/answer-runner-kind.sh
ANSWER_RUNNER_KIND_CASE=g1 bash scripts/e2e/answer-runner-kind.sh
ANSWER_RUNNER_KIND_CONTROL=1 bash scripts/e2e/answer-runner-kind.sh
ANSWER_RUNNER_KIND_CONTROL=2 bash scripts/e2e/answer-runner-kind.sh
ANSWER_RUNNER_KIND_CONTROL=3 bash scripts/e2e/answer-runner-kind.sh
```

Run on amd64 Linux with Docker, Go, kubectl, git, curl, jq, awk, cmp, diff, sha256sum and `timeout`.
The branch's worker image must exist at its `sha-<12 hex of HEAD>` tag before the proof runs.
A run through `e2e.yaml` builds that image first, in its `head-worker-image` job (`.github/ci-notes/ci-job-worker-image.md`).
A local run needs the tag published already.
The script reads that tag's digest and installs the pinned kind binary, unless `LEGION_E2E_KIND` names one.

The daemon container runs the production `run` function from a mounted Go test driver.
That driver supplies fixture GitHub responses and App tokens.
Only its compile uses the Go overlay that turns off the tmux broker answer gate.
The worker image and its `legion` executable, including the native sidecar, are unmodified.
This is a controlled memory and recovery test, not a supported tmux deployment.
[The answer-loop proof](answer-loop.md) checks that stock Legion leaves brokered tmux answers off.
A ClusterIP Service on port 13370 selects the daemon pod and does not set `publishNotReadyAddresses`.
The rig builds Envoy, Dispatch and the secrets broker from the checkout and uses PostgreSQL with pgvector.
The daemon trades an isolated test identity at that broker to make its Dispatch calls.
The memory checks deliver questions and read their replies through Envoy; they do not exercise Dispatch answer delegation.
The daemon starts four Oh My Pi panes under tmux, runs one turn per pane, and suspends each claim.
An Anthropic Messages fixture holds four requests open until the script releases them or their processes exit.
For the watch leg, a test-only extension grows the marked answer's Oh My Pi process while the fixture holds all four replies.

| Check | Evidence |
| :--- | :--- |
| `daemon-pod` | The native sidecar and daemon share a disk-backed `answer-runner` volume capped at 2Gi, and the script prints both container memory limits. |
| `stopped-sessions` | The daemon suspends four real Oh My Pi tmux panes, and the script reads each completed turn from PostgreSQL. |
| `runner-child-before-resume` | The runner's PID namespace rejects a premature exit record while the exact child lives. The child is held through an attempted resume; its exact exit frame precedes the worker launch. |
| `four-concurrent-answers` | With four requests held, the daemon runs no Oh My Pi process and the runner's cgroup peak stays below 4Gi. |
| `watch-stops-one-answer` | The runner stops the marked Oh My Pi group without restarting, the daemon stays ready, and only that answer fails. |
| `oom-preconditions` | Four model requests are in flight, the daemon is ready, and neither container has restarted. The kernel OOM leg then holds one exact child during an active rule cancellation and freezes the runner before applying memory pressure. |
| `daemon-readiness-through-oom` | Once per second the script reads pod `Ready`, daemon readiness and both restart counts while the runner restarts after a kernel OOM kill. |
| `service-recovery-after-oom` | The daemon endpoint is ready and the Service answers `GET /healthz` with HTTP 200 within 30 seconds of the replacement runner's ready transition in pod status (`state.running.startedAt`, not the first ready sample). |
| `faults-and-controller` | `legion state --json` lists one `runner_exit_unknown` pass per interrupted question. The operator's resume cannot bypass a missing frame. |
| `answer-after-restart` | After a daemon restart, the recorded uncertain claim still refuses an operator resume and admits no new model call. The original controller pass remains once per question, and two unrelated claims answer. |
| `negative-control-blanket-fence` | A scratch database mutation adds one reservation for the first unrelated claim: only its question is passed on, with no model call, while its unrelated peer answers in the same live batch. |
| `negative-control-auto-resume` | A scratch database mutation removes only the unresolved claim's reservation. The same real daemon rule that refused to resume it after restart now launches its recorded session. |
| `daemon-crash-with-live-answer-children` | A test-only Unix socket proxy retains two runner connections when the daemon is killed. Both exact child identities survive. The worker with its reservation stays stopped; deleting only the control reservation before the same crash lets its worker launch while its old child lives. |
| `disk-peaks` | The script prints the highest sampled disk use across the answer legs for the engine and the runner's writable layer. |
| `negative-control` | The control's final verdict names `daemon-readiness-through-oom` and reports that the daemon lost readiness or restarted after memory allocation began. |
| `negative-control-watch-off` | The watch leg fails at the runner restart check with `OOMKilled` after the marked answer starts to grow. |
| `negative-control-runner-unready` | The replacement runner starts but never becomes ready, and the Service check fails after 30 seconds with the endpoint still unready and no HTTP 200, while the daemon container stays ready. |

In the watch leg, the three held peers answer after release, and the daemon passes only the marked question to the controller as `omp_failed`.
In the kernel OOM leg, the daemon must stay ready and must not restart.
Before triggering the kill, `daemon-readiness-through-oom` waits up to 15 seconds for the EndpointSlice watch to show a ready daemon endpoint.
`service-recovery-after-oom` requires a watch event with no ready daemon endpoint during the overrun.
It also requires a sampled `GET /healthz` through the Service with a non-200 status during the overrun.
The script reads the daemon pod's endpoint in the Service's EndpointSlices and sends `GET /healthz` to the ClusterIP from a separate pod that runs the worker image's `curl`.
The script records the sampled endpoint state and HTTP status beside the runner's readiness in `service-readiness.log`.
It prints the sampled time when either the endpoint was not ready or the request did not answer 200.
It records watch events in `endpoint-watch.jsonl` and watch errors in `endpoint-watch-errors.log`.
The script counts the watch as ended early only if kubectl has already exited when the script stops the watch.
`kubectl get --watch` can exit 1 or 0 when the script sends `SIGTERM`, so its exit status does not distinguish an early exit.
The script reports the approximate time the pod's `Ready` condition reads `False` without requiring a particular value or duration.

`ANSWER_RUNNER_KIND_CASE=g1` runs the crash check with two of the seeded claims and skips the memory and runner-replacement legs.
The proxy runs in a separate container with the same socket volume, and does not replace the runner.
It passes ordinary frames unchanged and withholds stop frames only for the first two crash-marked invocations.
The script compares Linux process IDs and start ticks before and after the kill and checks for an exit frame independently of the claim-state reads.

A default run uses four fresh clusters in sequence, all with the same worker image.
The isolation arm must pass, and all three controls must fail at their expected checks.
Control `1` removes `runner_socket` and the sidecar.
It puts Oh My Pi and the same kernel OOM load in the daemon's 4Gi container.
Control `2` keeps the sidecar and runs only the watch leg with `--memory-watch=false`.
Control `3` skips the four-answer success and memory-watch legs and gives the runner a readiness probe that always fails.
It checks that the client can reach the daemon directly, triggers the same runner OOM, and observes the Service for 30 seconds from the first sample where the replacement runner has started.
All three controls fail by design when run alone.

Disk readings prefer kubelet `stats/summary`: `usedBytes` for the `answer-runner` volume and `rootfs.usedBytes` for the runner.
If a kubelet reading is missing, `du` measures the engine directory or the runner's overlay upper directory, which holds only writable files.
The script labels each peak by its source.
The no-sidecar control has neither runner disk path.

`ANSWER_RUNNER_EVIDENCE_DIR` holds the transcript, manifests, pod status, logs, replies and readiness samples, plus `disk-samples.tsv` in the isolation and watch-off arms.
`answer-broker-overlay.diff` records the test driver's one-line configuration change.
The isolation arm also keeps `endpoint-watch.jsonl` and `endpoint-watch-errors.log`.
If unset, the script creates and prints a new evidence directory under `${TMPDIR:-/tmp}`.
The default run keeps the control evidence under `negative-control/`, `negative-control-watch-off/` and `negative-control-runner-unready/`.
The script deletes the last cluster and its service containers on exit.
