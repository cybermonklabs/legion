
## What your base commit holds (read before you start)

Your workspace's parent is the top of a stack on `ef808e8f`: W0's contract (`refactor(bus): the window's Sender contract with Stop, the fence and the pin loop, with today's behaviour`), the reply path (`feat(bus): the outbox's reply path as one type of internal/bus, ...`: `internal/bus/reply_path.go` and its tests, the observer in `nats.go`, the core-subscription code back to main's), the take helper and the take-over test split (`internal/dispatch/duty/dutytest/hold.go`, `outbox/message_ids_takeover_test.go`), and the docs. List them with `jj log --no-pager -r 'ef808e8f..@-' --no-graph -T 'description.first_line() ++ "\n"'` from your workspace.

- `cmd/dispatch` does not compile at this base (`outbox_connection.go` calls the removed `CoreSubRefused`); another worker rewrites it. Run nothing of `cmd/dispatch` unless your brief owns it.
- W0's window `Stop` refuses later sends only; `BatchRefusals` answers only a passed deadline and a failed pin as the window's refusal (the stop and the fence are not yet among them); `ErrBatchSubjectTooLong` is declared and returned by nothing; the window and `bustest.FanOutBatch` give every item's answer before the outcome, and an outcome already in at once.
- These seven `internal/bus` tests fail at `ef808e8f` too, unchanged (W0 ran the whole package at both): `TestAGateRefusesAStampedServerReadWithoutItsCommit` (needs Bazel's x_defs), `TestAPublishsBoundRunsOnItsClientsClock/PublishReportingDuplicate`, `TestAPublishThatFailedWhileReconnectingIsNeverSent`, `TestPublishBoundsReconnectWhenNATSUnavailable/core` and `/jetstream`, `TestABucketLookupTheServerNeverAnswersEndsAtTheHangGuard`, `TestARefusalOfAnotherSubjectDoesNotAnswerAnUnansweredLookup`. Report them as pre-existing, not as yours.
- `go vet -tags odatrace` fails at the base in `internal/testnats` (it needs Bazel's patched nats-server); run the other tags.
- `-race` needs `CGO_ENABLED=1` in this pod.
- The `internal/bus/reply_path*` files, `recovery.go` and `core_permission_test.go` are finished; change none of them.
