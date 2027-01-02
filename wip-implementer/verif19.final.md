All on the build cluster. This pull request's head is `0a726ed4fda0`. It holds `main` up to `96c9a9aeadf3`, #22605 at `4330ab2c1199`, #22631 at `d3c41ef6baf8`, #22016 at `30123f902fe9`, #22438 at `f6f55e26c459`, #23152 at `b689774f13c6` and #22574 at `1a03dae89544`.

`ci` runs almost only the small tests. So I also ran each larger test that Bazel names for this change, those with the server of an earlier release and those with a browser among them. Since `acc0ebbf140d`, which holds all these pull requests, only tests changed, `refs/blocks.go` went back to the text of `main`, and two lines moved: `OwnerRules` stands above `Handler` in the two routes that create an issue.

| What ran | At | Result |
|---|---|---|
| `ci`: 1,032 tests, 185 of the 226 of `cmd/dispatch` and those of the outbox among them | the head | passes |
| `go vet -tags testhooks` over all of `packages/envoy`, with its tests, and over `cmd/dispatch` with `issuerls_previous` too | the head | passes |
| `//:gazelle_test`, `projectowners_test`, and the test with a server of the release before: `dispatch_issue_rls_previous_test` | the head | passes |
| The tests that the checks `c-fixed` and `c-same` name | the head | passes |
| The other 41 tests of `cmd/dispatch`: the 24 parts of `dispatch_test`, more with a server of an earlier release, and memory bounds | 25 at the head, 16 at `acc0ebbf140d` | passes. The 16 ran again at the head: 14 pass, and the two that compare two builds are red there, see below |
| The 285 web tests of `packages/dispatch` that need a browser | 170 at `0b02192d0e91`, 115 at the head | passes |
| The other larger tests of `packages/envoy`, `packages/pi-legion`, `packages/daemon` and `scripts` that `ci` does not run | `acc0ebbf140d` to the head | passes, but for one part of the daemon's tests at the head, see below |
| The small tests that `ci` at `7d203419821c` had not run, 832 | `33211431a85f` | 817 pass. The 15 others ran again alone, at the head, and pass |
| This head merged with the merge train's group: both Go packages compile and vet, and the tests of `closes`, `delivery`, `projects`, `access`, `rest`, `issues`, `cmd/dispatch` and the contracts | `6c08521d98bd` | both packages compile and vet. 354 of the 358 tests pass. The four others are red in the same way on that group without this pull request, see below |

**Tests that were red first.** Four of the five tests named above could be red because of this change, and I repaired them. Other tests were red in Jobs that ran many at once, and passed alone or with few others, at the same commit or a later one. Nearly all had reached a limit of time: the 60 s that one test may take, or the deadline of the test binary. One, part 85 of the daemon's tests, had used 835,584 bytes of heap where 772,695 are allowed. Some had got a flag for Go tests from my own command. Six of them I also ran alone on `main`, and they pass there too; `docs_norace_joined_text_test`, for example, takes 26.4 s here and 26.5 s there.

**Larger tests that are red at the head.** I found none that fails because of this change:
- `daemon_test_shard_54`: the tests of this part share one limit of time, and it ended while `TestACancelledSlotRestoredAndPassedOnDispatchTellsEachEndTheDaemonRead` cleaned up. Two runs of `main` today are red in the same test in the same way, 53276013565 and 53280302521. It was red in two of three runs at the head and in none of two on `main` at `96c9a9aeadf3`; in the second red run the time ended in two other tests. So I measured the slow test alone, 20 times on each side. All 40 runs pass, and the median is 23.8 s at the head and 24.0 s on `main`.
- `dispatch_twobuild_same_test`: two of five runs at the head pass, and one of three on `main` at `96c9a9aeadf3`. Three reds, one here and two on `main`, are tests that wait for each other until the time ends, which #23031 repairs. In one run here four tests took longer than the 60 s that one test may take. In the last, `TestAKilledHeadsSendsAreFinishedOnceAfterARollback` saw one message two times. I explain that by a race in the test: it lets the stopped server's requests go on before the test's own listener has seen that server end. On `main`, with a listener that does not see it, the test is red three times of three with the same message. With a wait for it, the test passes 20 times of 20 at the head, and without the wait it passed 10 of 10 there and on `main`. The log of the red run holds no times, so that it was this race is not proven.
- `dispatch_twobuild_previous_test`: two of two runs at the head are red on a limit of time, each in another part. Its run on `main` is red on such a limit too, in a third part. At `acc0ebbf140d` it passes.

**The four that are red in the merge with the group**, each red there without this pull request too: `dispatch_role_failure_rollback_test` (#23031 with #22268), `projects_test_shard_1` (#21708), `dispatch_twobuild_same_test` (#22848), and `dispatch_twobuild_previous_test` (#22848 and #22379).

**The closes of the table above, measured once more at the head** by this issue's tester: 960 closes, the slowest took 66 ms.

Four earlier heads have results that are not repeated at this one: `7d203419821c`, before #23152 and #22574; `b3fa116bee7b`, before that, with an older #22631; `b880f37be131`, before #22016 and #22438; and `c210dbf444db`, before #22631.

| What ran | At | Result |
|---|---|---|
| The closes of the table above once more, this branch alone | `b880f37be131` | passes, in two runs of 960 closes: with 11,160 issues the slowest close took 80 ms and 179 ms, with 1,336 it took 40 ms and 61 ms. No event is missing. In the first run the probe counted each read of an order as failed, by a fault of its own; in the second, with that corrected, none of the 807 reads failed |
| The linked-root test of the daemon, with a real Dispatch | `b3fa116bee7b` | passes |
| The whole daemon against this server: the 112 shards of `internal/daemon`, `internal/admit`, `internal/intake`, `internal/workflow`, and the two scripts that compare Dispatch's order with the daemon's | `c210dbf444db` | 104 of the 112 shards pass, and the rest pass whole. Eight tests are red, all of them `main`'s, see below |
