# prod-run-judge.ts

Judges a production acceptance run's records, transcribed into one JSON document ([which records go where](#reading-acceptance-records)).

```sh
bun scripts/e2e/prod-run-judge.ts run-1 < evidence.json   # one merge, of the joined task
bun scripts/e2e/prod-run-judge.ts run-2 < evidence.json   # two merges, early's and finish's
```

It prints `PASS: …` and exits 0, `FAIL: <the first rule the run broke>` and exits 1, or `UNKNOWN: <the record it could not read>` and exits 2.
A missing or unreadable record is `UNKNOWN`, never a pass and never a `FAIL`: the steps response, the plan, the merge inventory, the working-copy receipts, the post-merge check evidence, the cross-issue need, the daemon's application time of early's merge, a time that is no UTC RFC 3339 time.
Times are read to the nanosecond ([`lib/dispatch-time.ts`](lib/dispatch-time.md)).

## Reading acceptance records

`bun scripts/e2e/prod-run-judge.ts run-1 < evidence.json` judges a run of the joined task's one merge, and `run-2` a run of two merges.
`evidence.json` contains the independently transcribed plan's task IDs and role words in `plan`, the issue's key and the items of its `GET /api/v2/issues/{key}/step-tasks` in `steps.issue` and `steps.tasks`, and task-keyed copy and pull request inventories in `copies` and `prHeads`.
Use the actual default branch in `defaultBranch`.
In `merges` retain each task, pull request number, base, merge commit SHA, merge time and landed paths.
For `early`, retain the time the daemon applied that merge in `appliedAt`, not the GitHub merge time.
In `checks` retain the distinct merge SHA and the recorded times when its post-merge check opened and passed; retain the automatic close time in `closed`.
Read `crossNeed` (a task block reference and satisfaction time) from the other scratch issue, not from a predicted schedule.
The judge does not establish where the records originated, validate Git ancestry, or prove how GitHub enforced the repository rules; retain those independent readings.

A missing record returns `UNKNOWN` rather than a pass or a `FAIL`.
For an acceptance claim run the corresponding negative control against the same judge with the run's actual evidence before reading its unmodified result.

## Rules of both runs

- Steps: the runs of the latest workflow generation each have a unique id of the issue and a task of the plan; a planned step's role is the plan's role at its place, it names its agent, session, model and result, and it ended after it started.
  Each planned step has exactly one passed run at its latest attempt, so a step run again after a return is judged by that run.

- Merges: exactly the run's number of merges into the default branch, each of a distinct pull request and task, and none into another branch.

- Close: every planned step of the run ended at or before the issue closed.
  Each merge's pull request is among its task's pull requests, and has one passed retro and one passed merge step, each ended at or before the close.
  Each merge has one post-merge check of its own merge commit, opened at or after the merge, passed after it opened, and passed before the close.

## run-1

- `left`'s and `right`'s implementer steps ran in different sessions and agents, overlapped in time, and used separate working copies.

- The one merge is `joined`'s.

## run-2

- The merges are `early`'s and `finish`'s, and `input` opened no pull request.

- `early`'s merge holds only `early`'s work, and `finish`'s exactly `finish`'s and `input`'s.

- `finish` started after the daemon applied `early`'s merge and after GitHub merged it.

- `finish` started after the cross-issue need was satisfied.

The judge keeps no rule of joined tester-and-reviewer steps or of a step that keeps its agent session through a key: main ships neither, and no check of the Verification document takes its evidence from such a rule.
