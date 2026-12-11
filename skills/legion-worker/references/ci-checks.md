# A check CI proves

Read it when a check of the issue's Verification document carries `ci_check` or `ci_target`, before you run, record, judge or write the line of any check.

## What it is

`ci_check` names the GitHub check run that proves the check at the head, as GitHub writes it: Dispatch matches the name exactly, and a job of a called workflow writes its check run as `<caller> / <job>`.
`ci_target` selects a Bazel target whose reports prove the check, not the reporting job's conclusion.
Optional `ci_test` and `ci_config` go only with `ci_target`, not `ci_check` or alone.
`ci_test` selects one reported case by its exact, case-sensitive name.
Nonblank `ci_config` selects one exact nonempty set of declared `--config` flags, excluding `ci`.
Blank or space-only `ci_config` means no selector.
Either kind has no `run`, its `when` is `before_merge`, and it names its `negative_control`.
The architect writes it as `skill://legion-architect/references/design-gate.md` says.

## No role runs it

A check carrying `ci_check` or `ci_target` is CI's.
No role runs its work in the pod or records a result for it: Dispatch refuses one with `409 CHECK_PROVED_BY_CI`.
`dispatch results --issue <issue>` derives the result from the named job's run for `ci_check` or target reports for `ci_target`.
It prints the derived result, its `A pass stands:` line, and the line for the PR body.
For a job-backed `ci_check`, those lines read:

```
- <id> (before_merge): <verdict> at <sha> by ci (CI run <name>, <conclusion>), <currency>. <text>
  A pass stands: <yes, from ci | no | not known>.
  Pull request line: - Check <id> (before_merge): <verdict> at <sha>, from CI run <name>. <words>
```

When a job's run gives no result, the line reads `CI run <name> has no result (<case>)`, the case one of:

- `not_completed`: the run is still going.

- `absent`: no run of that name is at the head.

- `no_head`: Dispatch holds no pull request head of the issue.

- `not_derived_at`: `--at` names a commit that is no head Dispatch reads the run at; the line's sentence names those heads.
  Read the results again with `--at` at one of them, or with no `--at`.

- `neutral`, `skipped` or `cancelled`: the run concluded and proved nothing.

- `github_unreadable`: Dispatch could not read GitHub; treat it as a run still going.

A `ci_target` no-result line names the Bazel target and shares the `no_head` and `not_derived_at` restrictions.

## What each role does

- The implementer copies each such check's `Pull request line` into the `Checks` block.
  The next role that writes the body reads that line again and replaces a no-result line.

- The tester runs and records only checks with neither `ci_check` nor `ci_target`.
  A `ci_target` check goes in `failures` only when its derived result fails.
  A `ci_check` check goes in `failures` only when its derived result fails, its run concluded `skipped`, `neutral` or `cancelled`, or it names a job held back without its label, whose run is `absent` until the label is on (the last bullet below).
  A run still going fails no round: say so in `implementerProof.how`.

- The reviewer waits for a run still going by its name, polling nothing until CI's settlement wakes it, and neither approves nor requests changes for that check until it concludes.

- A job the repository runs on a pull request only under a label does not run without it.
  A job that holds its own steps then has a run concluded `skipped`; a job that calls a workflow has only its own run, under its bare name, concluded `skipped`, and no job of the called file starts, so the run a check names (`<caller> / <job>`) is `absent`.
  Follow the repository's own documents for which jobs it holds back, their labels, and when to add or remove each label.
  If adding a label does not start a run, use a trigger that the repository documents for the current head.
  A `ci_check` reads the named run at each head, so the label of a job that a `ci_check` of the issue names stays on while the check names it.

## A name that no run answers

When the head's checks have settled and no run of the name answers:

1. Read the merge state first (`gh pr view <n> --json mergeStateStatus`): a `DIRTY` head gets no `pull_request` run, and the forward merge cures it.

2. A held-back job's check is `absent`, not `skipped`, on a pull request without the job's label when the job calls a workflow: the calling job concludes `skipped` under its bare name, and no job of the called file starts.
   The check's name is right: the implementer adds the label and starts a run as the repository's documents specify.
   Each other role sends the issue back to the implementer for it, as for any check with no pass.

3. Otherwise the check's name is wrong, as a called workflow's job named without its caller is (`<job>` for `<caller> / <job>`).
   Each tester and reviewer step sends it to the architect as a finding with `envoy_publish`; with neither step, the implementer sends it during retro.
   No role fails the round or requests changes for it.

## What the evidence is

The named job's run (`ci_check`) or target reports (`ci_target`) are the check's proof at the head.
No role repeats that work, even when it is a unit or integration suite.
A job-backed pass proves only that the job passed there, and a target-backed pass proves only what its selected reports show.
The tester, or the implementer with no tester step, still proves the real surface with the checks CI cannot run.
