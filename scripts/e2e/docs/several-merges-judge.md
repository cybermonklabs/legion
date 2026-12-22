# several-merges-judge.ts

Judges a [`single-node-acceptance.sh`](single-node-acceptance.md) run of the `two-merges` plan from the run's own records.
The plan has three tasks:
`left` marked `merges="true"`, so it merges by itself;
`right`, which merges with `combine`;
and `combine`, which needs both and has an implementation step, so it starts only once `left`'s merge is on the default branch.

```sh
bun scripts/e2e/several-merges-judge.ts --repo OWNER/REPO --capture <runner capture directory> [--drop-merge TASK]
```

It reads the shared runner's capture ([`staging-run.ts`](staging-run.md)): `steps.json`, `issue.json` (its status and `closed_at`), `results.json` (each check's results) and `prs.json`, and the files of each merged pull request from GitHub.
A pull request is a task's when that task's step records name it.

A run passes when:

- exactly two pull requests merged into the default branch, one `left`'s and one `combine`'s;

- `left`'s merge holds only `runs/<KEY>/left.txt`, and `combine`'s holds `right.txt` and `combine.txt` and not `left.txt`;

- `combine`'s first step started after `left`'s merge;

- the issue is `done`, and it closed after both merges, after every step but a retro ended (Legion opens a retro at the close of a run that had none), and after each check of its Verification document had a standing pass (`pass_stands`); an issue with no check is `UNKNOWN`.

The last line is `PASS: …`, `FAIL: <the first rule the run broke>` (exit 1), or `UNKNOWN: <the record it could not read>` (exit 2).
`--drop-merge TASK` takes that task's merge out of what it read: the one-merge control, which must fail on the same run's records.
Run `bun test scripts/e2e/several-merges-judge.test.ts` for its fixture controls, each rule broken once.
