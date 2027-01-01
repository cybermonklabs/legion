# daemon-writes.ts

This counter attributes writes in a single-node acceptance run from the daemon's outbox audit and recorded review submissions, and from GitHub's own records of the test repository.
It cannot see a local process or an HTTP request that leaves neither record.
It is not the process recorder used by the separate `v-outbox-keeps` verification.
The single-node Go test `TestSingleNodeCounterControlLive` (`packages/daemon/internal/daemon/single_node_counter_live_test.go`) runs it against the fake GitHub, `githubtest.Hub`.
An operator can run it over any store and repository it can read.

```sh
bun scripts/e2e/daemon-writes.ts install --dsn-file FILE
bun scripts/e2e/daemon-writes.ts count --dsn-file FILE --repo OWNER/REPO --issue KEY [--issue KEY…] --since TIME [--until TIME] [--steps-file FILE] --out DIR
```

`FILE` holds the daemon store's PostgreSQL DSN, so the password is in no command line.

## The outbox record

The outbox runner deletes a row once its action is done, so a read of the outbox after a run misses finished rows.
`install` adds the table `single_node_outbox_audit` and a trigger that copies every insert, update and delete of an outbox row into it, with the time of the write.
Run it once the daemon has booted and migrated its store, and before the run's issues exist.

A row deleted while it held a lease ran (the runner's `finishLease`); a row deleted with no lease was dropped unrun and counts nothing.
A row counts only when it was queued in [`--since`, `--until`]; any audit entry of the issues in that window is the daemon seen at work.
These kinds can write in historical builds; the reader still recognizes them:

| kind | write |
| :--- | :--- |
| `issue_branch` | creates or moves `legion/<KEY>` |
| `task_branch` | creates a task's branch and join branch, merges its needs into the join branch, and opens the pull request of a task with no implementation step; the task's branch is the one the store names (`plan_tasks.branch`: a slug or a later give can differ from the task's id), else `legion/<KEY>.<task>` |
| `task_pull_requests_close` | closes pull requests of the issue's other tasks, each with a comment first |
| `task_copy_remove` | removes a task's working copy on the host: a local write with no GitHub record |

`workspace_remove` removes the issue's execution worktree at its close, and a `supervise` start provisions the clone and that worktree; these are outside this count.
The report lists each `workspace_remove` that ran as not counted.
Every other kind is listed as a kind that writes nothing (`knownReadKinds`).
A row of a kind in no list is named in the verdict, and it stops a `ZERO`.

A record in the window shows the daemon at work even without an outbox row.
A review is counted (`review_submit`) only when GitHub shows the recorded review ID on the same pull request, repository and issue branch.
The App's login alone does not attribute the write.

## The GitHub record

`count` reads, in [`--since`, `--until`], every write GitHub records on the branches `legion/<KEY>` and `legion/<KEY>.*` of each issue:
the repository's activity (branch creations, pushes, force pushes, deletions), and for each pull request whose head is one of those branches its opening, its closes, reopens, merges and head deletions, its reviews and its comments.
Every list is read page by page, by the cursor of each page's `Link` header, the pull requests' events, reviews and comments among them.
The activity, newest first, stops at a page that ends before `--since`; the pull requests are read whole, since one created before `--since` can take a close, a merge, a review or a comment inside the window.
A page that cannot be read, or a list past 100 pages, stops the read, and the verdict is `UNKNOWN`.
GitHub's actor cannot distinguish the daemon from a role that uses the same App; attribution uses the outbox, review records and step records instead.

Each row that ran is matched to the writes of its own branch, pull request or comment within 10 s either side of its run, and each daemon review to its review's id.
Each such write is one daemon write, and a local row is one.
A push no record made is attributed to an agent where a step of `--steps-file` (the runner's `steps.json`) ended at the commit it pushed.
A pull request's opening, close, review or comment no record made stays unattributed, even on a pull request a step names: the number names the subject of the write, not who made it.
So does an agent's push at a commit no step ended at, such as one inside a step.

## The verdict

The first line is `daemon writes: <VERDICT> <count>`, and the report lists each daemon write with its kind, branch or pull request and time.
`input.json`, `github-raw.json` and `verdict.json` in `--out` keep what it read and decided.

- `COUNT n`: n writes were attributed to the daemon.
  A positive count does not establish that no other write occurred.

- `ZERO 0`: the records show the daemon at work, no observed write remains unconfirmed or unclassified, GitHub was read whole, and any observed GitHub writes were attributable to agent pushes.
  The verdict is limited to these records.

- `UNKNOWN 0`, with each reason:
  neither the audit nor the review records show the daemon at work on the issues;
  GitHub could not be read whole;
  a write row ran or a review was recorded, but GitHub does not show the write (the read may miss the repository or the branches);
  a write row had not finished;
  a GitHub write matches no row and no agent's push;
  or a row's kind is in neither list.

## Controls

`TestSingleNodeCounterControlLive` first checks that an issue the daemon never saw reads `UNKNOWN`.
Parking an idle issue in Dispatch shows activity in the daemon's audit but makes no repository write; that window must read `ZERO 0`.

On a source whose daemon has the `submitted_reviews` table and whose `legion` tool has `submit_review` (`packages/pi-legion/src/tools.ts` names it), the implementer opens a scratch pull request on the positional plan `counter` (`implementer reviewer`), the form such a source reads.
Its reviewer posts one comment review directly and another through the daemon, both as the same GitHub App.
GitHub must show both; the daemon's recorded review must be the sole write in `COUNT 1`, and the direct review must be listed separately as unattributed.
A source without the `submitted_reviews` table uses the original, real branch creation at admission as its positive control.
A source of the task model keeps the table for older plugins but its tool has no `submit_review`, so its run has neither positive control: after the `UNKNOWN` and `ZERO` controls it fails `control-positive` as `UNKNOWN` and exits 1, since it counted no daemon write.
The driver never inserts an outbox row or deletes a branch to force that write.

The same positive window read against a different repository must be `UNKNOWN` because the recorded write is absent from that repository's GitHub records.
The Go test reads a second repository on the fake GitHub, `other/counter-blind`, for this control.
