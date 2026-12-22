# several-merges-judge.ts

Judges a [`single-node-acceptance.sh`](single-node-acceptance.md) run of the `two-merges` plan from the run's own records.
The plan has three tasks:
`left` marked `merges="true"`, so it merges by itself;
`right`, which merges with `combine`;
and `combine`, which needs both and has an implementation step, so it starts only once `left`'s merge is on the default branch.

```sh
bun scripts/e2e/several-merges-judge.ts --repo OWNER/REPO --capture <runner capture directory> [--drop-merge TASK] \
  [--early-merge TASK [--link-removed-at TIME] [--merger-ran TASK]]
```

It reads the shared runner's capture ([`staging-run.ts`](staging-run.md)): `steps.json`, `issue.json` (its status and `closed_at`), `events.json` (the issue's status moves, which `--early-merge` reads), `results.json` (each check's results) and `prs.json`, and the files of each merged pull request from GitHub.
A pull request is a task's when that task's step records name it.

A run passes when:

- exactly two pull requests merged into the default branch, one `left`'s and one `combine`'s;

- `left`'s merge holds only `runs/<KEY>/left.txt`, and `combine`'s holds `right.txt` and `combine.txt` and not `left.txt`;

- `combine`'s first step started after `left`'s merge;

- the issue is `done`, and it closed after both merges, after every step but a retro ended (Legion opens a retro at the close of a run that had none), and after each check of its Verification document had a standing pass (`pass_stands`); an issue with no check is `UNKNOWN`.

The last line is `PASS: …`, `FAIL: <the first rule the run broke>` (exit 1), or `UNKNOWN: <the record it could not read>` (exit 2).
`--drop-merge TASK` takes that task's merge out of what it read: the one-merge control, which must fail on the same run's records.

`--early-merge TASK` judges a `taken-merge` run, in which a person merged `TASK`'s own pull request on GitHub before `TASK` entered its merge.
Its rules come before the rules above, so a run that broke them fails on them whatever else it went on to do:

- `TASK`'s own pull request merged into the default branch before `TASK`'s first merge step began; where it did not, the run did not make its case, and the judge says `UNKNOWN`;

- each merge step of `TASK` names no agent and no session, and ended passed: the record of a merge GitHub already made, which the take writes whole and no merger runs;

- a merge step of another task names its agent, so the capture names a merger where one ran (else `UNKNOWN`: an empty agent could be a field the capture lacks);

- the issue's first move to Dispatch's status `testing` (verifying) or `done` came after the last merge and, with `--link-removed-at`, after the moment the person removed the link that held the issue's close.

`--merger-ran TASK` puts the agent and session of another task's merge step on `TASK`'s merge steps: the merger control, which must fail on the same run's records with `FAIL: a merger agent ran TASK's merge`.
Run `bun test scripts/e2e/several-merges-judge.test.ts` for its fixture controls, each rule broken once.
