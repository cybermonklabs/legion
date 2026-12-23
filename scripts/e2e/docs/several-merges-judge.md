# several-merges-judge.ts

Judges a [`single-node-acceptance.sh`](single-node-acceptance.md) run of the `two-merges` plan from the run's own records.
The plan has three tasks:
`left` marked `merges="true"`, so it merges by itself;
`right`, which merges with `combine`;
and `combine`, which needs both and has an implementation step, so it starts only once `left`'s merge is on the default branch.

```sh
bun scripts/e2e/several-merges-judge.ts --repo OWNER/REPO --capture <runner capture directory> [--drop-merge TASK]
```

It reads the shared runner's capture ([`staging-run.ts`](staging-run.md)): `steps.json`, `issue.json` (its status and `closed_at`), `results.json` (each check's standing pass and results) and `prs.json`.
It first reads the capture's `index.json`, and answers `UNKNOWN` when it is missing or names an error for `inventory.json` (the run's discovered branches and pull requests) or for a file it reads: a `prs.json` read from part of the run's pull requests reads like the whole.
Times are read to the nanosecond ([`lib/dispatch-time.ts`](lib/dispatch-time.md)), so a step or a pass recorded later in the same millisecond as the close reads as after it.
From GitHub it reads the files of each merged pull request, and a compare of `left`'s merge commit with `combine`'s merged head.
A pull request is a task's when that task's step records name it.

A run passes when:

- exactly two pull requests merged into the default branch, one `left`'s and one `combine`'s.
  GitHub also closes `right`'s pull request as merged when `combine`'s merge lands: the daemon joins `right`'s head into `combine`'s branch, so that merge carries `right`'s join commit onto the default branch.
  GitHub's record of the merges onto the default branch (its `pr_merge` and `merge_queue_merge` activity) names only merges made there.
  A merged pull request whose merge commit that record names is a merge of its own.
  One it does not name, and which a recorded merge holds in its head, is carried by that merge when it reads as merged at or after it, and is a merge of its own, landed earlier by a queue or a push, when it reads as merged before; one no recorded merge holds is `UNKNOWN`, and so is a record that cannot be read;

- `left`'s merge holds exactly `runs/<KEY>/left.txt`, and `combine`'s exactly `right.txt` and `combine.txt`;

- `combine`'s merged head holds `left`'s merge commit (the compare shows it behind by none), so `combine` started from the joined work of its needs, `left`'s merge among them: the files of a pull request are a three-dot diff, which a `combine` cut from `right`'s work alone also passes;

- each of the six task and role pairs, `left`, `right` and `combine` each with an `implementer` and a `reviewer`, holds a passed step;

- `combine`'s first step started after `left`'s merge;

- the issue is `done`, and it closed after both merges, after every step but a retro ended (Legion opens a retro at the close of a run that had none), and after each check of its Verification document passed: its pass stands (`pass_stands`), and the result its standing pass names (`pass_stands.results`, Dispatch's pick, not the newest raw pass) was recorded before the close.

An issue with no check, a standing pass whose result the record lacks, and a compare GitHub did not answer are `UNKNOWN`.
The last line is `PASS: …`, `FAIL: <the first rule the run broke>` (exit 1), or `UNKNOWN: <the record it could not read>` (exit 2).
`--drop-merge TASK` takes that task's merge out of what it read: the one-merge control, which must fail on the same run's records.
Run `bun test scripts/e2e/several-merges-judge.test.ts` for its fixture controls, each rule broken once, among them a run with no step of `right`, a third file in `combine`'s merge, a newer pass than the one that stands, a step and a pass later in the same millisecond as the close, and a capture whose index names a failed inventory; `//scripts:bun_test_e2e_drivers` runs them in CI.
