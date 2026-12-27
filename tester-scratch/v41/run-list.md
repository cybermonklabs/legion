# Tester's run-or-carry list, Verification v43 and spec v36

Written before any run at the final head. The diff is each check's own since its last qualifying pass.

| Check | Decision | Last qualifying pass | Reason from the diff since |
| --- | --- | --- | --- |
| c-order | run: every case and all 29 controls | none at any head | Never passed. The rule for an event that may have been sent before and the start without ENVOY_MACHINE_ID are new |
| c-stream | run: 10 tests with -race, the 2.10 row, its 3 controls | 778054f0 at 8df3c00b | Main came in and changed internal/bus/stream.go; stream_batched_test.go changed |
| c-import | run: the CI label and its control, with two more of mine | 04926880 at 8df3c00b | The merge of main brings Go files from the whole repository, which is what the check reads |
| c-burst, pod test | run with the control of a window of 1 | the pod half at 8df3c00b; the check has no recorded pass | lane_batch.go, batch_read.go, publisher.go and window_batch.go changed |
| c-burst, feedback pair | not mine to run: INFRA-7159's at 8df3c00b | none | I judge from the diff and the pair's logs whether it counts at this head |

Nothing is carried.

## Where each part of c-order runs

- One Job by `go test`: the outbox, bus, duty, natsgrant and cmd/dispatch cases, the containment render, the AWS health check, the component's variable, and the controls but 27.
- One Job by Bazel labels: both rows on nats-server 2.10.29, c-import with its controls, c-stream's third control on 2.10.29, and the compose tests.
- In the pod: the roll of two real processes with control 27, and the real programs (kill, pause, NATS restarts, starts without the variable).
