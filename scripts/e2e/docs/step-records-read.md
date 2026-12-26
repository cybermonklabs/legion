# step-records-read.sh

- `step-records-read.sh`

  Read the step records of one finished issue that ran a legacy step plan using the operator's own credential.
  The reader requires a matching role record for each planned step and records for the retro and merge.
  Every record has ended, each step and retro names an agent, and each step names a model.
  A task plan or an unavailable read gives `UNKNOWN`.

```sh
scripts/e2e/step-records-read.sh <ISSUE>     # → "PASS: <ISSUE>: <n> records; …", exit 0
```

The check after the merge: once the release that records each step reaches a deployment, one real issue runs to done there, and this script reads that issue's step records and judges them by its plan.
It runs `dispatch steps --issue <ISSUE>` once and prints what the command printed, then `dispatch plans --project <PROJECT> --since 1970-01-01T00:00:00Z` once (`<PROJECT>` is the key's part before its number) and prints the line of `<ISSUE>` alone, then one verdict.
The explicit window lists every finished issue of the project under the plain header, as [`plan-ratings-read.sh`](./plan-ratings-read.md#plan-ratings-readsh)'s read does: with no `--since` the command lists only the newest issues that have a plan or a rating, under another header.
The header counts all finished issues, including other issues that used task plans.
Only the target's legacy plan row supplies steps to judge.
In the steps answer it reads the header, then, where the records of the issue's newest run name an experiment, the line `Experiment <experiment>: variant <variant>.` right after it, and then one run per line; that line anywhere else is no run.
A run's line may end, after its 16 words, with ` profile <profile>`, then its pull request (` pr <owner>/<name>#<number>`), then its commits (` at <start>..<end>`, each the commit's first 10 hex digits or `-`), and then the check a fix fixes (` fix of <check>`: a plain word with no space, quotation mark, backslash or control character, or one JSON string).
The profile is printable ASCII with no space, at most 128 characters, and the pull request's repository is an owner/name and its number counts from 1.
Valid older lines without a profile or a pull request still parse; a missing profile word, a duplicate profile or pull request, either one after what follows it, or any other malformed tail is no run.
The steps it wants come from the plan of the issue's newest run, as Dispatch holds it, not from the records, so a record lost for the last step fails as one lost for any other.
A record of a step counts whatever task it names: a run whose task was stopped and replaced keeps records of its own.
It runs where the operator runs `dispatch` by hand, with the operator's own credential: the `dispatch` command on PATH, the session the operator's shell names (`DISPATCH_HOST`, `DISPATCH_SESSION_ID`) and the deployed Dispatch and token the operator's `envoy.json`, or `DISPATCH_URL` and `DISPATCH_TOKEN`, name.
It sets none of those, reads no credential of its own, writes nothing and starts nothing.
It reads an issue that is done, so every step of it has ended.

| exit | printed | when |
| :--- | :--- | :--- |
| 0 | `PASS: <ISSUE>: <n> records; steps 1 to <m> of its plan (<steps>), …` | the read lists a record of each step of the plan, 1 to its last, in the role the plan names for it (the step's role, before any `:key`), and of the retro and of the merge; every record has ended; every record of kind `step` or `retro` names an agent; every record of kind `step` names the model that answered; a merge record with no agent passes with the line `the merge has no agent: no merger ran it: <line>`, since GitHub merged the pull request before a merger started and the record says so |
| 1 | one `FAIL: …` line per fault | the read lists records and one does not hold: a place with no record (`no record of step 5 (acceptance:owner)`, `no record of the merge`), a step whose records name another role than the plan's (`…: its records name tester`), a record that never ended, a step or retro with no agent, a step with no model; each line names the record as the command printed it |
| 2 | `UNKNOWN: <reason>` | the target uses a task plan, a command failed, `dispatch` is missing, or the answers do not identify the target and its work. This includes a missing or duplicate target, a count mismatch, an unreadable run or plan, an issue with no records, and a plan with more than one task because the command prints only the first task's steps. A usage error also exits 2 and prints usage on stderr. |
