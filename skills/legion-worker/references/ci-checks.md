# A check CI proves

Read it when a check of the issue's Verification document carries `ci_check`, before you run, record, judge or write the line of any check.

## What it is

`ci_check` names the GitHub check run that proves the check at the head, as GitHub writes it: Dispatch matches the name exactly, and a job of a called workflow writes its check run as `<caller> / <job>` (on cybermonklabs/legion, `test / test` or `dispatch-browser / merge`).
Such a check has no `run`, its `when` is `before_merge`, and it names its `negative_control`.
The architect writes it as `skill://legion-architect/references/design-gate.md` says.

## No role runs it

A check carrying `ci_check` is CI's.
No role runs its work in the pod or records a result for it: Dispatch refuses one with `409 CHECK_PROVED_BY_CI`.
`dispatch results --issue <issue>` reads the named run at the head of the issue's pull request and prints the one result it derives, its `A pass stands:` line, and the line for the PR body:

```
- <id> (before_merge): <verdict> at <sha> by ci (CI run <name>, <conclusion>), <currency>. <text>
  A pass stands: <yes, from ci | no | not known>.
  Pull request line: - Check <id> (before_merge): <verdict> at <sha>, from CI run <name>. <words>
```

When the run gives no result, the line reads `CI run <name> has no result (<case>)`, the case one of:

- `not_completed`: the run is still going.

- `absent`: no run of that name is at the head.

- `no_head`: Dispatch holds no pull request head of the issue.

- `not_derived_at`: `--at` names a commit that is no head Dispatch reads the run at; the line's sentence names those heads.
  Read the results again with `--at` at one of them, or with no `--at`.

- `neutral`, `skipped` or `cancelled`: the run concluded and proved nothing.

- `github_unreadable`: Dispatch could not read GitHub; treat it as a run still going.

## What each role does

- The implementer copies each such check's `Pull request line` into the `Checks` block.
  The next role that writes the body reads `dispatch results` again and replaces a no-result line.

- The tester runs and records only the checks with no `ci_check`.
  A `ci_check` check goes in `failures` only when its derived result is a fail, its run concluded `skipped`, `neutral` or `cancelled`, or it names a job held back without its label, whose run is `absent` until the label is on (the last bullet below).
  A run still going fails no round: say so in `implementerProof.how`.

- The reviewer waits for a run still going by its name, polling nothing until CI's settlement wakes it, and neither approves nor requests changes for that check until it concludes.

- A job the repository runs on a pull request only under a label (on cybermonklabs/legion, the slow suites) does not run without it.
  A job that holds its own steps then has a run concluded `skipped`; a job that calls a workflow, as each such job on cybermonklabs/legion does, has only its own run, under its bare name (`test`), concluded `skipped`, and no job of the called file starts, so the run a check names (`test / test`) is `absent`.
  The implementer adds that job's own `lane:<output>` label, then pushes, because the workflow starts on a push and not on a label.
  On cybermonklabs/legion, name the need in the pull request body and follow `CONTRIBUTING.md`, "Pull requests and merging": add a held-back suite's `lane:<output>` label when the issue's `ci_check` names its job, when only that suite runs a test that proves the change, or when the change fixes that suite's failure that removed the pull request from the merge queue, and before approval of changes to `packages/envoy/internal/dispatch/store/migrations/**` or `packages/envoy/internal/pgmigrate/**`, add the label for each suite that the `changes` job's log lists as held back (keep a job's label on while a `ci_check` of the issue names it, and see `.github/ci-notes/ci.md`, "How a slow suite is held back on a pull request", for when to remove a label).
  On cybermonklabs/legion the label acts on the pull request's runs alone: the merge queue runs a slow suite when the queue's own generator selects it against the queue's base, whatever the labels, so a change can merge with no run of a held-back job its paths select and no check names, and ci-ok's `not run at this head:` line names that job on the pull request.
  No job runs on a pull request in part: on cybermonklabs/legion test, pi-legion and envoy-infra-go are held back, while tooling-checks, pi-legion-build and envoy-infra-build, their builds and checks, run on every pull request, each job's check named `<job> / <job>` (`test / test`, `tooling-checks / tooling-checks`).
  The browser suite's ordinary pull-request lane is dispatch-browser-pr, whose checks are named `dispatch-browser-pr / <job>`.
  When the run selects the full lane (`lane:dispatch_browser`), it replaces that subset: its `@pr` rows prove in `dispatch-browser / <job>`, and no `dispatch-browser-pr / <job>` run exists.
  On cybermonklabs/legion a check of the edited-migrations, gofmt, OpenAPI or pmdoc steps names `envoy-go-build / envoy-go-build`, which every pull request runs; envoy-go-checks is envoy's script tests, a held-back slow suite, and a check naming it for those steps passes under its label with none of them run.

## A name that no run answers

When the head's checks have settled and no run of the name answers:

1. Read the merge state first (`gh pr view <n> --json mergeStateStatus`): a `DIRTY` head gets no `pull_request` run, and the forward merge cures it.

2. A held-back job's check is `absent`, not `skipped`, on a pull request without the job's label when the job calls a workflow, as each held-back job on cybermonklabs/legion does (`test / test`, `dispatch-browser / merge`): the calling job concludes `skipped` under its bare name, and no job of the called file starts.
   The check's words are right: the implementer adds the label and pushes, and each other role sends the issue back to the implementer for it, as for any check with no pass.

3. On cybermonklabs/legion, `dispatch-browser-pr / <job>` is absent only while the run selects the full browser lane, which runs the same `@pr` rows in `dispatch-browser / <job>`.
   Where the label was added for one run, the check's words are right: `lane:dispatch_browser` comes off once that run passes, and the next push runs the subset again.
   When another `ci_check` of the issue names a `dispatch-browser / <job>`, whose label stays on, the check's words are wrong as in 4: the architect names `dispatch-browser / <job>` for the issue's `@pr` rows too.

4. Otherwise the check's words are wrong, as a called workflow's job named without its caller is (`test` for `test / test`).
   Each tester and reviewer step sends it to the architect as a finding with `envoy_publish`; with neither step, the implementer sends it during retro.
   No role fails the round or requests changes for it.

## What the evidence is

The named job is the check's proof at the head, and no role repeats it, even when it is a unit or integration suite.
It proves only that the job passed there: the tester, or the implementer with no tester step, still proves the real surface with the checks CI cannot run.
