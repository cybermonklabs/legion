# prod-run-judge.ts

Judges a production acceptance run's records, transcribed into one JSON document, as [`prod-run.md`](prod-run.md#reading-acceptance-records) says which records go where.

```sh
bun scripts/e2e/prod-run-judge.ts run-1 < evidence.json   # one merge, of the joined task
bun scripts/e2e/prod-run-judge.ts run-2 < evidence.json   # two merges, early's and finish's
```

It prints `PASS: …` and exits 0, `FAIL: <the first rule the run broke>` and exits 1, or `UNKNOWN: <the record it could not read>` and exits 2.
A missing or unreadable record is `UNKNOWN`, never a pass and never a `FAIL`: the steps response, the plan, the merge inventory, the working-copy receipts, the post-merge check evidence, the cross-issue need, the daemon's application time of early's merge, a time that is no UTC RFC 3339 time.
Times are read to the nanosecond ([`lib/dispatch-time.ts`](lib/dispatch-time.md)).

## Rules of both runs

- Steps: the runs of the latest workflow generation each have a unique id of the issue and a task of the plan; a planned step's role is the plan's role at its place, it names its agent, session, model and result, and it ended after it started.
  Each planned step has exactly one passed run at its latest attempt, so a step run again after a return is judged by that run.

- Merges: exactly the run's number of merges into the default branch, each of a distinct pull request and task, and none into another branch.

- Close: every planned step of the run ended at or before the issue closed.
  Each merge's pull request is among its task's pull requests, and has one passed retro and one passed merge step, each ended at or before the close.
  Each merge has one post-merge check of its own merge commit, opened at or after the merge, passed after it opened, and passed before the close.

## run-1

- `left`'s and `right`'s implementer steps ran in different sessions and agents, overlapped in time, and used separate working copies.

- `joined`'s tester and reviewer each started after both inputs passed, read the same head, and overlapped; its acceptance started after both passed.

- The one merge is `joined`'s.

## run-2

- The merges are `early`'s and `finish`'s, and `input` opened no pull request.

- `early`'s merge holds only `early`'s work, and `finish`'s exactly `finish`'s and `input`'s.

- `finish` started after the daemon applied `early`'s merge and after GitHub merged it.

- `early`'s and `finish`'s keyed implementer step kept one agent session.

- `finish` started after the cross-issue need was satisfied.

## Controls

`bun test scripts/e2e/prod-run-judge.test.ts` breaks each rule once, among them a planned step that ended after the close and one that ended later in the same millisecond, a step run again after a return, and each missing record, which must be `UNKNOWN`.
The fixture controls are not acceptance evidence.
