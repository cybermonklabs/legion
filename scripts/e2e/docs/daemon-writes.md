# daemon-writes.ts

The counter of every git and GitHub write the Legion daemon makes in one run.
It reads two records, neither of them a log:
the daemon's outbox, and GitHub's own records of the test repository.
[`single-node-acceptance.sh`](single-node-acceptance.md) runs it; an operator can run it over any store and repository it can read.

```sh
bun scripts/e2e/daemon-writes.ts install --dsn-file FILE
bun scripts/e2e/daemon-writes.ts count --dsn-file FILE --repo OWNER/REPO --issue KEY [--issue KEY…] --since TIME [--until TIME] [--steps-file FILE] --out DIR
```

`FILE` holds the daemon store's PostgreSQL DSN, so the password is in no command line.
Run `bun test scripts/e2e/daemon-writes.test.ts` for the judge's fixture controls.

## The outbox record

The daemon makes each of its git and GitHub writes as an outbox action, but for the reviews its review route posts, and its runner deletes an outbox row once the action is done.
A read of the outbox after a run therefore finds nothing.
`install` adds the table `single_node_outbox_audit` and a trigger that copies every insert, update and delete of an outbox row into it, with the time of the write.
Run it once the daemon has booted and migrated its store, and before the run's issues exist.

A row deleted while it held a lease ran (the runner's `finishLease`); a row deleted with no lease was dropped unrun and counts nothing.
A row counts only when it was queued in [`--since`, `--until`]; any audit entry of the issues in that window is the daemon seen at work.
These kinds can write:

| kind | write |
| :--- | :--- |
| `issue_branch` | creates or moves `legion/<KEY>` |
| `task_branch` | creates a task's branch and join branch, merges its needs into the join branch, and opens the pull request of a task with no implementation step |
| `task_pull_requests_close` | closes pull requests of the issue's other tasks, each with a comment first |
| `task_copy_remove` | removes a task's working copy on the host: a local write with no GitHub record |

`workspace_remove` removes the issue's execution worktree at its close, and a `supervise` start provisions the clone and that worktree; the spec's v-outbox-keeps counts neither, so the report lists each `workspace_remove` that ran as not counted.
Every other kind is listed as a kind that writes nothing (`knownReadKinds`).
A row of a kind in no list is named in the verdict, and it stops a `ZERO`.

The daemon's review route keeps each review it posted in its store's `submitted_reviews`; `count` reads those of the issues, and each one GitHub records is a daemon write (`review_submit`), whichever role asked for it.
So a build whose reviewers submit through that route reads `COUNT` on any run with a review step, and a zero expectation on such a build needs a plan with no review step or a reviewer that posts its review itself.

## The GitHub record

`count` reads, in [`--since`, `--until`], every write GitHub records on the branches `legion/<KEY>` and `legion/<KEY>.*` of each issue:
the repository's activity (branch creations, pushes, force pushes, deletions), and for each pull request whose head is one of those branches its opening, its closes, reopens, merges and head deletions, its reviews and its comments.
It reads the activity pages newest first, by the cursor of each page's `Link` header, until a page ends before `--since`, and stops at 100 pages, `UNKNOWN`.
The daemon and the implementer agents act as one App, so GitHub's actor cannot tell them apart; the outbox and `submitted_reviews` do.

Each row that ran is matched to the writes of its own branch, pull request or comment within 10 s either side of its run, and each daemon review to its review's id.
Each such write is one daemon write, and a local row is one.
The writes neither record made are attributed to an agent where a step of `--steps-file` (the runner's `steps.json`) ended at that commit or on that pull request, and are listed as unattributed otherwise.
That attribution reads what the agents report, not who wrote: a daemon write made outside the outbox and the review route, to a branch at an agent's commit, would read as the agent's.

## The verdict

The first line is `daemon writes: <VERDICT> <count>`, and the report lists each daemon write with its kind, branch or pull request and time.
`input.json`, `github-raw.json` and `verdict.json` in `--out` keep what it read and decided.

- `COUNT n`: the daemon made n writes.

- `ZERO 0`: the outbox shows the daemon at work on the issues and no write row, GitHub was read, and every GitHub write on the run's branches is an agent's.

- `UNKNOWN 0`, with each reason:
  the audit holds no row of the issues (the counter did not see the daemon work on them);
  GitHub could not be read;
  a write row ran and GitHub shows no write it made (the read may miss the repository or the branches);
  a write row had not finished;
  a GitHub write matches no row and no agent's step;
  or a row's kind is in neither list.

## Controls

`single-node-acceptance.sh --scenario counter-control` runs four, each on the live rig:
an issue the daemon never saw must read `UNKNOWN`;
a window after the issue's branch row, with the daemon still at work on the issue, must read `ZERO 0`;
an `issue_branch` row inserted into the outbox, which makes `legion/<KEY>` again after the driver deleted it, must read `COUNT 1`;
and that same window read against another repository must read `UNKNOWN`, since the row ran and GitHub there shows no write.
The fixture tests hold the same four judgments and the attribution rules.
