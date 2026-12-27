# review-head-relaunch.sh

- `review-head-relaunch.sh`

  the daemon starts a reviewer again at the head its pull request moved to before it sends the reviewer its next task, on `review-range.sh`'s rig (check `c53-review-workspace`'s daemon arm):
  the reviewer of a first round is launched at the pull request's head H1, which `claims.review_launch_head` records at that launch's generation, and its task names `Recorded review head: H1.` just before its two closing sentences;
  after the reviewer requests changes, the implementer pushes H2 and the tester passes, the reviewer is launched again on its session at H2, at a higher generation, and the task of the second round names H2 and reaches that launch alone;
  the operator's task sent at the unchanged H2 reaches the same launch, and no launch follows;
  and the same two rounds with no push send the second task to the launch at H1, with no launch between.
  No GitHub, no cluster

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/review-head-relaunch.sh     # → "review head relaunch e2e: PASS in <n>s (evidence: <dir>)", exit 0
```

The daemon arm of check `c53-review-workspace`: when the head the daemon records for an issue's pull request moves between two review rounds, the whole daemon starts the reviewer again on its session at the new head before it sends the reviewer its task, and that task names the new head.
[`shared-review-kind.sh`](./shared-review-kind.md#shared-review-kindsh) exercises ordinary writable reviewer workspaces and normal development tools in real tmux and issue-pod launches.
It advances the fixture head through the runtime and resumes the reviewer at the new recorded commit.
This proof checks the daemon's decision to start the reviewer again and where it sends the task.
It runs where [`review-range.sh`](./review-range.md#review-rangesh) runs, with the same inputs and refusals, on that proof's rig (`startReviewRange`, `roundOne`, `requestChanges`, `roundTwo` and `reviewRangeGitHub` in `internal/daemon/review_range_live_test.go`), and the `driver` check builds a test binary of `TestReviewHeadRelaunchLive` (`internal/daemon/review_head_relaunch_live_test.go`, `-tags e2e`).
A run in an issue pod, from a clone of the working copy under `TMPDIR` after `bun install --frozen-lockfile`, took 97 s with a warm Go build cache: 2 s for the prerequisites, 1 s for the broker, 69 s building the driver and 25 s for the proof, whose first 7 s build Dispatch.

Two issues are seeded in `testing` on open pull requests at their first heads, each with its tester's launch for the boot to relaunch.
Each launch is the package's fake runtime's, which records the spec the daemon handed it.
The reviewer's launch head is that spec's `ReviewHead` and `ReviewBase`, which the tmux runtime hands its pane as `LEGION_REVIEW_HEAD` and `LEGION_REVIEW_BASE` (`specs.reviewerEnvironment`) and the Sandbox runtime its pod (`podkind.go`), and `claims.review_launch_head` at `claims.review_launch_generation`, which the daemon writes with the process that launch started.
The process of a generation is the pane the driver brings up with that launch's boot token: its shim dials the worker stream with it, and its session takes the claim's role on the package's `noticeListener`, Envoy's listener stand-in, once it registers, which closes the queue of the pane before it; the pane takes each task the daemon publishes to the role as Oh My Pi takes the card, writing the card's `message_end` on the worker stream.
So a task that reaches a pane reached that launch's process and no other.
Each check reads the task a launch's pane took, holds that it ends with the two sentences of its review round, and that `Recorded review head: <sha>.` (`reviewround.LaunchHeadLabel`) stands just before them, once.
A relaunch lets the old pane go by shutting its shim's write half (`relaunchClaimant`), and the new pane's session takes the role, so a task the daemon published while the old pane held the role is in the queue the old pane read, which the check reads to its end.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `round-1-launches-the-reviewer-at-the-first-head` | the relaunched tester of the first issue takes its task to resume its phase, writes its `test` handoff and completes with `pass`; the reviewer the daemon starts registers | the reviewer's launch reviews the base tip GitHub answers to H1; `claims.review_launch_head` is H1 at that launch's generation, which `GET /legion/v1/operator/claims` names; the task names test version 1 and `Recorded review head: H1.` |
| `round-2-relaunches-the-reviewer-at-the-moved-head` | the review App's `REQUEST_CHANGES` at H1; round 2 at H2 (`roundTwo`): the implementer's push of H2 and GitHub's synchronize; the implementer's completion at H2; the tester's second `pass` | a launch of the reviewer at a higher generation, resuming the session file its first launch registered, at H2, recorded so in `claims`; the task names test version 2 and `Recorded review head: H2.` and reaches that launch's pane, while the pane launched at H1, its task queue read to its end and its connection to its end, took no task after its task of round 1 |
| `a-send-at-the-same-head-relaunches-nothing` | the reviewer's turn ends, and once its claim is idle the operator's `legion claims deliver` (`POST /legion/v1/operator/claims/<token>/deliver`) sends it a task, the record still at H2 | the task reaches the same pane and names `Recorded review head: H2.`; for 3 s the runtime records no launch above that generation, which the daemon's state still names |
| `control-a-held-head-relaunches-nothing` | on the second issue, the same first round and request for changes, then round 2 at H1 (`roundTwo`): the implementer's completion at H1 with no push and the tester's second `pass` | the record still at H1; the task of round 2 reaches the pane launched at H1 in round 1 and names `Recorded review head: H1.`; for 3 s no launch follows |

The last step is the proof's control: it runs the same `roundTwo` as `round-2-relaunches-the-reviewer-at-the-moved-head` at the first head, which pushes nothing and relaunches nothing, so the generation that step reads rising is the moved head's doing and not the second round's.
The third step holds the other side of the same decision, a send to a process already at the recorded head, which starts nothing.
What the proof stands in for is `review-range.sh`'s: a native `nats-server`, `reviewRangeGitHub` as GitHub, placeholder App tokens, the package's `noticeListener` as Envoy's listener, and no agent.
`REVIEW_HEAD_RELAUNCH_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`) and the driver's output (`proof.log`).
