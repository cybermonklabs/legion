# review-range.sh

- `review-range.sh`

  The reviewer's next task names the commit from its previous completion.
  The proof uses the real Dispatch server and the whole daemon, as `handoff-records.sh` does.
  The first reviewer's task says ` Last reviewed commit: none.`.
  The reviewer completes with `changes` at head X. After the implementer pushes a new head and the tester passes, the second review task says ` Last reviewed commit: X.`.
  If the reviewed commit is cleared between the rounds, the second task says `none`. A GitHub review without a reviewer completion leaves the issue in reviewing and records no reviewed commit.
  The driver sends the implementer's push and GitHub's synchronize as envelopes.
  No GitHub, no cluster

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/review-range.sh     # → "review range e2e: PASS in <n>s", exit 0
```

The second review task ends with ` Last reviewed commit: <sha>.`.
The daemon keeps that commit from the first review completion in the reviewer's `phases.reviewed_head` column.
It runs where [`handoff-records.sh`](./handoff-records.md#handoff-recordssh) runs, with the same inputs and refusals:
`go`, `git`, `jj` 0.38 or later, `awk`, `bun` (after `bun install` at the checkout's root) and `python3`, and a loopback `LEGION_TEST_PG_DSN` whose role may create and drop Dispatch's database, on a server that offers `pgvector`.
The broker is the run's own, as for [`child-adoption.sh`](./child-adoption.md#child-adoptionsh).
A run took 51 s on a shared devbox under load with a warm Go build cache: 3 s for the prerequisites, 0 s for the broker, 20 s building the driver and 28 s for the proof, whose first 4 s build Dispatch.
The four checks are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s, and the `driver` check builds a test binary of `TestReviewRangeLive` (`internal/daemon/review_range_live_test.go`, `-tags e2e`).

The rig is `handoff-records.sh`'s (`startOnDispatch` and `seedIssues`, in `internal/daemon/handoff_records_live_test.go`):
the real Dispatch server on a database of its own, a project of the run's own (`RR<6 hex>`) with `acme/widgets` as its default repository, the whole daemon booted through `run` with `dispatch_url` at that server, each completion carrying its report, which the daemon writes as the handoff under the session its claim registered, and each claim brought to ready over the daemon's worker stream as its pane's shim brings it.
Three issues are seeded in `testing` on open pull requests whose heads are commit ids of 40 lowercase hexadecimal characters, each with its tester's launch for the boot to relaunch.
The reviewer first submits a request for changes through `POST /legion/v1/reviews/submit`, using its claim's grant.
The daemon posts it as the review App and exposes the receipt as `submittedReviews`. The issue stays in `reviewing`.
The reviewer then completes with its report, verdict `changes` and the commit it read.
The completion sends the issue back to `implementing` and records the reviewed commit. A GitHub review alone does neither.
Each check first holds that the task it reads is the reviewing task of its round:
it says `Phase: reviewing.` and names the tester's handoff of that round by its version, so a check of an absence cannot pass on a task of another round.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `round-1-names-no-commit` | the relaunched tester, prompted to resume its phase, writes its `test` handoff and completes with `pass`; the reviewer the daemon starts registers | the issue in `reviewing`; the reviewer's task names test version 1 and ends with ` Last reviewed commit: none.`, the commit's label in it once |
| `round-2-names-the-commit-of-round-1` | the reviewer posts a request for changes and then completes with `changes` at the first head; the implementer pushes a second head and completes there; the tester passes | the issue moves to `implementing` only after the reviewer's completion. The GitHub submission has a receipt, and `phases.reviewed_head` holds the first head. The second review task names test version 2 and the first head. |
| `control-no-record-no-commit` | the same first round and completion on a second issue; its reviewed commit is checked and cleared from the daemon's database before the second round | the second review task names test version 2 and ends with ` Last reviewed commit: none.` |
| `other-session-records-no-commit` | a GitHub request for changes at the first head, without a reviewer completion | the issue stays in `reviewing` and `phases.reviewed_head` stays empty |

The clear is a control: the task names the first head when the stored commit is left in place, and names `none` when it is cleared. The driver checks the first head was stored before clearing it.
What the proof stands in for:
the broker is a native `nats-server`; GitHub is one REST stand-in (`reviewRangeGitHub`: each repository with default branch `main`, each issue's branch listing its one open pull request at the head the step last set, which the implementer's completion reads, and that pull request answering at that head on a base tip of its own, mergeable and clean, which the reviewer's launch reads its base from: `readReviewBase` in `internal/daemon/github_reads.go`);
the Apps' tokens are placeholders; Envoy's listener is the package's `noticeListener`;
and no agent runs.
The stand-in answers every other route `404`, so the daemon's own read of the pull request, at its start and after each recorded handoff (`readIssuePullRequest` in `internal/daemon/issue_reads.go`), finds the head the envelopes left.
The reviews of a pull request are `githubReviews`' (`internal/daemon/review_fixtures_test.go`), which the review submission lists before it creates one, so a retry after a lost reply posts no second review.
`REVIEW_RANGE_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`) and the driver's output.
