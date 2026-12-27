# Tester's run-or-carry list, Verification v43 and spec v36

Head `565b5de3ee5787299da8a4ad6e8a69c17d0ceffd`, tree `1ed9211bc517eebe047888f24c4b83e82edddfb4`, merge base with main `8c236b76ea2301473459f69be6507a125644bbea`. Diffs from `8df3c00b7424db5c67c835d8f9224dcbfc5ddc55` are in `diffs/`.

Written before any run at the final head. The diff is each check's own since its last qualifying pass.

| Check | Decision | Last qualifying pass | Reason from the diff since |
| --- | --- | --- | --- |
| c-order | run: every case and all 29 controls | none at any head | Never passed. The rule for an event that may have been sent before and the start without ENVOY_MACHINE_ID are new |
| c-stream | run: 10 tests with -race, the 2.10 row, its 3 controls | 778054f0 at 8df3c00b | Main came in and changed internal/bus/stream.go; stream_batched_test.go changed |
| c-import | run: the CI label and its control, with two more of mine | 04926880 at 8df3c00b | The merge of main brings Go files from the whole repository, which is what the check reads |
| c-burst, pod test | run with the control of a window of 1 | the pod half at 8df3c00b; the check has no recorded pass | lane_batch.go, batch_read.go, publisher.go and window_batch.go changed |
| c-burst, feedback pair | not mine to run: INFRA-7159's at 8df3c00b | none | I judge from the diff and the pair's logs whether it counts at this head |

Nothing is carried in this run. Of c-burst, the feedback half stays open: no pair has run at this head. Whether INFRA-7159's pair at 8df3c00b counts is decided once both reports are in, on plan v103 step 6, and I put one fact to the architect with it: each batch and each single topic send now takes an uncontended in-process mutex (`priorSends`).

## Corrections after the independent reader (RunList565b)

- c-order, tests of a message past the max payload: three more run (`TestAMaxPayloadRefusalDoesNotWaitForAStalledWrite`, `TestPublishNamesAFramePastTheMaxPayloadTooLarge`, `TestACIPublishWhosePayloadIsPastTheMaxPayloadIsRefusedByItsPayloadCheck`).
- Control 11 also names `TestTheProbesFollowTheReplyPathsSettledOutcome`, and its test goes on past /readyz so that /healthz shows.
- A control counts only where its sentence's own failure line is in the log (`judge.py`), not where some test failed.
- Record as limits: 18 shows the single publish without an answer, and the role forward waits behind it. 28 shows the scan not fenced and the turn not lost. 29 takes out both guards, the outbox's window and the bus's refusal; each alone is x07 and x08. The paused holder without the variable is a holder with a window of 1.
- The roll's base is the head's merge base with main, `8c236b76`. Main's stream generation there is 9, the head's is 10.
- Added by me: a whole Dispatch process without the variable, on a server that enforces the grant without the row (`zz_tester_whole_start_test.go`), since the head's test dials the outbox itself.

## Where each part of c-order runs

- One Job by `go test`: the outbox, bus, duty, natsgrant and cmd/dispatch cases, the containment render, the AWS health check, the component's variable, and the controls but 27.
- One Job by Bazel labels: both rows on nats-server 2.10.29, c-import with its controls, c-stream's third control on 2.10.29, and the compose tests.
- In the pod: the roll of two real processes with control 27, and the real programs (kill, pause, NATS restarts, starts without the variable).
