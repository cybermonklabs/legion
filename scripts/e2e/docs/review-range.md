# review-range.sh

- `review-range.sh`

  a later review round is told the commit the review before it read, driven against the real Dispatch server this checkout builds and the whole daemon booted with `dispatch_url` at it, as `handoff-records.sh` drives them, with the reviewer's review submitted through the daemon's `POST /legion/v1/reviews/submit`, and the implementer's push and GitHub's synchronize as GitHub envelopes:
  the reviewer's task of a first round ends with ` Last reviewed commit: none.`;
  after the reviewer requests changes at head X, the implementer pushes a new head and the tester passes, the reviewer's task of the second round holds ` Last reviewed commit: X.`;
  with that commit cleared from the reviewer's phases row between the rounds, the second round's task names `none`;
  and a first round's review-App `REQUEST_CHANGES` the daemon holds no record of is set aside, leaving the issue in reviewing and no commit recorded.
  No GitHub, no cluster

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/review-range.sh     # → "review range e2e: PASS in <n>s", exit 0
```

`bazel test //scripts:review_range_test` runs the script whole on inputs that its target declares ([`lib/proofs.bzl`](./lib/proofs.md#libproofsbzl)), so it builds nothing and uses no network.
The prerequisites below are those of a run by hand.

The live proof that a later review round is told the commit the review before it read:
the task the daemon prompts the reviewer with in its second round holds ` Last reviewed commit: <sha>.`, the head the reviewer's own deciding review of the first round was submitted at, which the daemon keeps on the reviewer's phases row (`phases.reviewed_head`).
It runs where [`handoff-records.sh`](./handoff-records.md#handoff-recordssh) runs, with the same inputs and refusals:
`go`, `git`, `jj` 0.38 or later, `awk`, `bun` (after `bun install` at the checkout's root) and `python3`, and a loopback `LEGION_TEST_PG_DSN` whose role may create and drop Dispatch's database, on a server that offers `pgvector`.
The broker is the run's own, as for [`child-adoption.sh`](./child-adoption.md#child-adoptionsh).
A run took 51 s on a shared devbox under load with a warm Go build cache: 3 s for the prerequisites, 0 s for the broker, 20 s building the driver and 28 s for the proof, whose first 4 s build Dispatch.
The four checks are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s, and the `driver` check builds a test binary of `TestReviewRangeLive` (`internal/daemon/review_range_live_test.go`, `-tags e2e`).

The rig is `handoff-records.sh`'s (`startOnDispatch` and `seedIssues`, in `internal/daemon/handoff_records_live_test.go`):
the real Dispatch server on a database of its own, a project of the run's own (`RR<6 hex>`) with `acme/widgets` as its default repository, the whole daemon booted through `run` with `dispatch_url` at that server, each completion carrying its report, which the daemon writes as the handoff under the session its claim registered, and each claim brought to ready over the daemon's worker stream as its pane's shim brings it.
Three issues are seeded in `testing` on open pull requests whose heads are commit ids of 40 lowercase hexadecimal characters, each with its tester's launch for the boot to relaunch.
The reviewer submits its review through `POST /legion/v1/reviews/submit` with a grant of its claim, as its `submit_review` does, before it completes.
The daemon posts it as the review App to the stand-in at the head its record holds and records, in the same request, the review's id, the reviewer's claim, the session that claim registered, that head and the entry the claim served; the issue's state shows that record as `submittedReviews`, which the step reads back.
That record, not the review's body, makes the review the reviewer's own (`byReviewer` in `internal/workflow/review.go`), and only such a review recorded at the entry the reviewer's run stands at makes the daemon keep the head as the commit the reviewer read; no time is compared.
A review-App review the daemon holds no record of, as another Legion role posting under the same login would leave, is set aside and decides nothing, in the first round as in every later one.
Each check first holds that the task it reads is the reviewing task of its round:
it says `Phase: reviewing.` and names the tester's handoff of that round by its version, so a check of an absence cannot pass on a task of another round.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `round-1-names-no-commit` | the relaunched tester, prompted to resume its phase, writes its `test` handoff and completes with `pass`; the reviewer the daemon starts registers | the issue in `reviewing`; the reviewer's task names test version 1 and ends with ` Last reviewed commit: none.`, the commit's label in it once |
| `round-2-names-the-commit-of-round-1` | the reviewer's `REQUEST_CHANGES` at the first head, submitted through the daemon; the implementer's push of a second head and GitHub's synchronize; the implementer's `implement` handoff and its completion at that head; the tester's second `test` handoff and its `pass` | `implementing`, with `submittedReviews` naming the review under the reviewer's claim and session at the first head and `phases.reviewed_head` of the reviewer at the first head; the pull request at the second head; `testing`; then `reviewing`, with the reviewer's task naming test version 2 and holding ` Last reviewed commit: <first head>.` |
| `control-no-record-no-commit` | the same first round and review on the second issue; `phases.reviewed_head` of its reviewer cleared in the daemon's database; the same second round | the first round's task ends with ` Last reviewed commit: none.`; the column holds the first head before the clear and reads empty after it; the second round's task names test version 2 and ends with ` Last reviewed commit: none.`, where the step before it, the same run with the clear left out, names the first head |
| `other-session-records-no-commit` | the same first round on the third issue; a review-App `REQUEST_CHANGES` at the first head published as GitHub's webhook, which the daemon holds no record of | the first round's task ends with ` Last reviewed commit: none.`; the issue still in `reviewing`, the review set aside, with `phases.reviewed_head` of the reviewer empty, where `round-2-names-the-commit-of-round-1`, the same first round with the reviewer's submitted review, moves the issue to `implementing` with the column at the first head |

The proof's controls: with `RoundSentence` in `internal/reviewround/reviewround.go` writing no sentence, `round-1-names-no-commit` fails, its task naming no ` Last reviewed commit: none.`.
With the write of `phases.reviewed_head` taken out of `internal/workflow/review.go` and the step before it left out, `control-no-record-no-commit` fails before its clear, the column reading empty where it should hold the first head.
With `byReviewer` in `internal/workflow/review.go` taking a review-App review with no record as the reviewer's own, `other-session-records-no-commit` fails, the issue leaving `reviewing`.
What the proof stands in for:
the broker is a native `nats-server`; GitHub is one REST stand-in (`reviewRangeGitHub`: each repository with default branch `main`, each issue's branch listing its one open pull request at the head the step last set, which the implementer's completion reads, and that pull request answering at that head on a base tip of its own, mergeable and clean, which the reviewer's launch reads its base from: `readReviewBase` in `internal/daemon/github_reads.go`);
the Apps' tokens are placeholders; Envoy's listener is the package's `noticeListener`;
and no agent runs.
The stand-in answers every other route `404`, so the daemon's own read of the pull request, at its start and after each recorded handoff (`readIssuePullRequest` in `internal/daemon/issue_reads.go`), finds the head the envelopes left.
The reviews of a pull request are `githubReviews`' (`internal/daemon/review_fixtures_test.go`), which the review submission lists before it creates one, so a retry after a lost reply posts no second review.
`REVIEW_RANGE_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`) and the driver's output.
