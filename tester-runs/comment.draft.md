**The key fill ran to its end beside live agreements without a fault, on release 103.0.0 and on 102.7.0.** No write was refused, none took over 3 s, there was no deadlock, and no agreement was lost or changed. What the runs do not show stands below.

Two servers of the release took the writes, and one of them ran the fill. The test database held about 100,000 agreements and 30,000 rows of `decision_keeps`, all without keys when the fill began. From 1 s before the fill until 10 s after it, 12 people and their agents agreed with decisions and answers and took back, and 4 agents edited and uploaded documents.

| Release | Pace of the fill | Fill took | Writes | Refused | Over 3 s | Longest | Deadlocks |
|---|---|---|---|---|---|---|---|
| 103.0.0 | the default (duty 0.25, 2 MB/s) | 2 min 16 s | 26,472 | 0 | 0 | 0.71 s | 0 |
| 103.0.0, people with old agreements of their own | the default | 2 min 3 s | 29,157 | 0 | 0 | 0.70 s | 0 |
| 103.0.0 | full | 1 min 20 s | 14,538 | 0 | 0 | 1.14 s | 0 |
| 103.0.0, a second time | full | 1 min 2 s | 15,061 | 0 | 0 | 0.63 s | 0 |
| 102.7.0 | full | 58 s | 13,600 | 0 | 0 | 0.69 s | 0 |
| `c1d2d269b0fa`, the merge of #20481 | full | 1 min 1 s | 15,744 | 0 | 0 | 0.64 s | 0 |

After each run:

- The agreements are the ones that the writes left, each with its person, text and time. The 100,000 that nobody touched are unchanged.
- `decision_keeps` and the view `answer_agreements` agree with `agreements`.
- No row of `agreements`, `decision_keeps`, `artifacts` or `asks` is without both a project and an owner. The second run on 103.0.0 at each pace found the same for `comments`, `events` and `document_blocks`.
- Each step that `key_fills` names has ended, and the fill never stopped itself.

**People can change their own old agreements while the fill runs.** In the run named so in the table, each of the 12 people already had agreements from before the fill. 2,381 times one of them agreed again or took back while that row had no keys yet, 314 of these times while the fill worked on `agreements`. None was refused, and each agreement stood as the writes left it.

`graph_tuples` still has rows without keys, as planned: it is no step of this fill and gets its step with #17900.

**A paused fill, with the older build writing again: no fault in the one state that was tried.** The fill of 103.0.0 was paused just after the step `decision_keeps` had started, with `agreements` already filled. No document was without keys then. For one minute, people used both 103.0.0 and `42f3fd732fbc`, the build that production ran at 04:55Z: 12,394 writes, 0 refused, 0 over 3 s, 0 deadlocks. Then the older build was stopped, and the fill went on and ended, with the same result as above. A rollback while the fill runs, or in an earlier step, was not tried.

**The next release may arrive while the fill of 103.0.0 runs: no fault.** This is [#22250](https://github.com/cybermonklabs/legion/pull/22250) at `ec4ef1a3907c`, which takes `decision_keeps` out of the fill. A server of 103.0.0 filled while people used it. Then the migration ran, both releases served for 20 s, and the old server left.

| The migration came during the step | It took | Writes | Refused | Over 3 s | Longest | Deadlocks | Who ended the fill |
|---|---|---|---|---|---|---|---|
| `agreements` | 3.6 s | 16,840 | 0 | 0 | 0.91 s | 0 | the new server, with 129 steps open when the old one left |
| `decision_keeps`, 1,712 of 30,000 rows filled | 2.2 s | 17,761 | 0 | 0 | 0.58 s | 0 | the old server, before it left |

No agreement was lost or changed, and both servers showed them alike. Most rows of `decision_keeps` stay without keys then, as the change intends. The pace of the fill was lowered from just before the migration until the old server left, so that the migration met an open step. The run is marked red, because my test wrongly demanded open steps in the second case too.

**The old tables can go while people use Dispatch and the fill runs: no fault.** This is the draft [#22929](https://github.com/cybermonklabs/legion/pull/22929) at `1cab19a2d3df`, before its join with `main`. A server of #22250 (`ec4ef1a3907c`) served 12 people, 4 agents that edited documents and 4 people who read decisions without a pause. This is no result for the checks of #22929.

| The migration of #22929 came | It took | What it did | Refused meanwhile | Longest write | Longest read |
|---|---|---|---|---|---|
| with one decision that differs between the old table and `agreements` | 1.0 s | stopped, named the one decision, and changed nothing | 0 | 0.47 s | 0.10 s |
| with all equal, while the fill worked on `agreements` | 2.6 s | took away the table, the view, and every old link and value of the graph | 0 | 0.70 s | 0.43 s |

- In the whole run there were 17,268 writes and 4,953 reads, 0 refused, 0 over 3 s and 0 deadlocks. The longest was 0.87 s. Both releases then served together for 20 s, and the new one alone at the end. No agreement was lost or changed.
- The first file of the migration was refused its lock 6 times and got it at the 7th try, after about 1.4 s. It may try for 3 minutes. So warnings "was refused a lock" are normal in the log of this deploy.
- Not shown: several servers of #22250 at once, a long transaction that holds `agreements` or `artifacts`, and the new server taking over a running fill. The old server ended the fill before it left.

**Not shown:**

- **The same for a person's old row of `decision_keeps`.** The test looked for missing keys only in `agreements`. The step `decision_keeps` filled 30,000 of the 30,800 rows. The other 800 got their keys in another way, and the test did not record when, or whether somebody changed one of them before that. All 30,800 were right at the end.
- **A deadlock in a paused fill, if a document without keys does exist then.** The trigger on `artifacts` reads `started_at` and not the pause, so the code allows it. No run had such a document.
- **Most steps with rows to fill.** Only 13 or 14 of the 170 steps had any on this database, and nobody wrote a comment, a message or a new question during the fill.
- **The amount of data in production:** how long the fill takes there, and its load on the disk and the replica.
- **Many edits of documents without keys while the fill runs.** There were 14 to 22 in each run of the table, because so small a table is filled within seconds.
- **A second server of the same release taking over the fill,** or a restart in the middle of it. Only the takeover by the next release was seen, once.
- **Taking back an agreement with a decision over HTTP.** There is no route for it yet, so the test called the store function.
- **The fault that INFRA-10019 repairs:** an agreement keeps its person as owner when its question's file gets a first project between the two steps. No run did that.

**Set by hand:** the test took the keys off the rows before the fill, because a fresh database has them already. In the runs on the two releases it also marked `search_items` as done, as [agent-infra#29410](https://github.com/theorem-labs/agent-infra/pull/29410) does in production.

**The first two runs stopped at the step `embedding_issue_sources`, and that was the test's fault.** It had opened a step that Dispatch closes for good when it drops that table. In production that step is closed (read at 04:12Z). The same stop would follow if somebody opened every step again after a restore. Logs: [the two stopped runs](dispatch://INFRA-10514/artifact/tester-first-fill-runs-tar-gz).

**To run it again:** take the branch `wip/INFRA-10514-tester` and see `tester-runs/README.md`, or apply [the test as a patch](dispatch://INFRA-10514/artifact/tester-fill-test-patch). One run is `legion-remote-test.sh --ref <commit> --bazel //packages/envoy/cmd/dispatch:tester_fill_full_test --cpus 12 --mem 24Gi --test-disk 32Gi`, with `tester_fill_pace_test` for the default pace, `tester_fill_rollback_test` for the paused fill, and `tester_fill_rollout_test` or `tester_fill_drop_test` with `--two-builds-previous <older release>` for the roll-out and for the deletion. As long as the older release is not on `main`, its build also needs the check "is no commit of main" taken out of `packages/envoy/scripts/release-source.sh`, on a scratch branch only. The logs are in `gs://theorem-build-io-us-central1/results/legion/<run>/artifacts.tar.gz`:

| Run | Id |
|---|---|
| 103.0.0, default pace | `20270102T041819Z-c85e7b260496-5288` |
| 103.0.0, default pace, people with old agreements of their own | `20270102T050245Z-364a74c4d0ab-7759` |
| 103.0.0, full pace | `20270102T041816Z-c85e7b260496-905b` |
| 103.0.0, full pace, the second time | `20270102T043542Z-38edede88b6d-c821` |
| 102.7.0, full pace | `20270102T041821Z-4afdfc57c565-bd77` |
| `c1d2d269b0fa`, full pace | `20270102T041434Z-a00b60623f13-1f93` |
| 103.0.0 paused, with `42f3fd732fbc` beside it | `20270102T041821Z-c85e7b260496-07cb` |
| #22250 rolled out into the fill of 103.0.0 | `20270102T071542Z-1489b1176679-cd96` |
| The old tables deleted by #22929 beside a server of #22250 | `20270102T084731Z-12b64e33141a-efbb` |
