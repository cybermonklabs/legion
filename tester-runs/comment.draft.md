**A whole key fill ran beside live agreements without a fault, on release 103.0.0 and on 102.7.0.** No write was refused, none took over 3 s, there was no deadlock, and no agreement was lost or changed. What the runs do not show stands below the table.

Two servers of the release ran the real fill from its first step to its last, on a test database with about 100,000 agreements and 30,000 rows of `decision_keeps`, all without keys when it began. The whole time, 12 people and their agents agreed and took back, on decisions and on answers, and 4 agents edited documents.

| Release | Pace of the fill | Fill took | Writes | Refused | Over 3 s | Longest | Deadlocks |
|---|---|---|---|---|---|---|---|
| 103.0.0 | the default (duty 0.25, 2 MB/s) | 2 min 16 s | 26,472 | 0 | 0 | 0.71 s | 0 |
| 103.0.0 | full | 1 min 20 s | 14,538 | 0 | 0 | 1.14 s | 0 |
| 103.0.0, a second time | full | 1 min 2 s | 15,061 | 0 | 0 | 0.63 s | 0 |
| 102.7.0 | full | 58 s | 13,600 | 0 | 0 | 0.69 s | 0 |
| `c1d2d269b0fa`, the merge of #20481 | full | 1 min 1 s | 15,744 | 0 | 0 | 0.64 s | 0 |

After each run:

- Each agreement is there with its person, text and time. The 100,000 that nobody touched are unchanged.
- `decision_keeps` and the view `answer_agreements` hold the same as `agreements`.
- No row of `agreements`, `decision_keeps`, `artifacts` or `asks` is without keys. The second run on 103.0.0 counted `comments`, `events` and `document_blocks` too, with the same result. Every step of the fill has ended.
- `graph_tuples` still has rows without keys, and that is as planned: it is no step of this fill. It gets its step with #17900.

**A rollback during the fill is safe in the order that the fill has by itself.** The fill of 103.0.0 was paused after the steps `agreements` and `decision_keeps` had started. No document was without keys then. `42f3fd732fbc`, which production ran at 04:55Z, wrote beside 103.0.0 for one minute: 12,394 writes, 0 refused, 0 over 3 s, 0 deadlocks. The fill then went on and ended, with the same result as above.

**Not shown:**

- **A deadlock in a paused fill, if a document without keys does exist then.** The trigger on `artifacts` reads `started_at` and not the pause, so the code allows it. No run had such a document.
- **The amount of data in production:** how long the fill takes there, and its load on the disk and the replica.
- **Many edits of documents without keys while the fill runs.** There were 14 to 22 in each run, because so small a table is filled within seconds.
- **Taking back an agreement with a decision over HTTP.** There is no route for it yet, so the test called the store function.
- **The fault that INFRA-10019 repairs:** an agreement keeps its person as owner when its question's file gets a first project between the two steps. No run did that.

**Two things were set by hand.** The test took the keys off the rows before the fill, because a fresh database has them already. In the runs on the two releases it also passed `search_items` by, as production does.

**The first two runs stopped at the step `embedding_issue_sources`, and that was the test's fault.** It had opened a step that Dispatch closes for good when it drops that table. The same stop would follow if somebody opened every step again after a restore. Logs: [the two stopped runs](dispatch://INFRA-10514/artifact/tester-first-fill-runs-tar-gz).

**To run it again:** take the branch `wip/INFRA-10514-tester` and see `tester-runs/README.md`. One run is `legion-remote-test.sh --ref <commit> --bazel //packages/envoy/cmd/dispatch:tester_fill_full_test --cpus 12 --mem 24Gi --test-disk 32Gi`, with `tester_fill_pace_test` for the default pace and `tester_fill_rollback_test` for the rollback. The logs are in `gs://theorem-build-io-us-central1/results/legion/<run>/artifacts.tar.gz`:

| Run | Id |
|---|---|
| 103.0.0, default pace | `20270102T041819Z-c85e7b260496-5288` |
| 103.0.0, full pace | `20270102T041816Z-c85e7b260496-905b` |
| 103.0.0, full pace, the second time | `20270102T043542Z-38edede88b6d-c821` |
| 102.7.0, full pace | `20270102T041821Z-4afdfc57c565-bd77` |
| `c1d2d269b0fa`, full pace | `20270102T041434Z-a00b60623f13-1f93` |
| 103.0.0 with `42f3fd732fbc` beside it | `20270102T041821Z-c85e7b260496-07cb` |
