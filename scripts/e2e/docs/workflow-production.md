# workflow-production.sh

- `workflow-production.sh`

  a real Go daemon built from the release under test takes work into a running workflow on tmux, with real Oh My Pi agents on a model route, a scratch Dispatch written by the person through the release's own `dispatch` CLI, and the real smoke repository, in one of three operations a run:
  an architect takes in and plans an unclaimed issue, a manager takes over planned, running work and keeps it, or a team claims one ready task of a child whose own team runs the rest.
  The run checks Dispatch's, the daemon's and GitHub's records before the operation, at the receipt, and at the named rehearsal stop.
  Devbox, from the operator's own session, or Legion issue pod

```sh
git worktree add --detach <dir> <commit>     # the release under test; unset, this checkout
WORKFLOW_PRODUCTION_RELEASE_TREE=<dir> \
LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_ANTHROPIC_KEY_FILE=<0600 file holding the gateway key> \
LEGION_E2E_MODEL_BASE_URL=<gateway base URL> LEGION_E2E_MODEL=anthropic/<id the gateway serves> \
  bash scripts/e2e/workflow-production.sh --operation take-in     # → "workflow production take-in rehearsal e2e: PASS", exit 0
WORKFLOW_PRODUCTION_RELEASE_TREE=<dir> WORKFLOW_PRODUCTION_IDENTITY_CAPTURE=<pending-check-capture> \
  bash scripts/e2e/workflow-production.sh --controls     # → "workflow production controls e2e: PASS"
```

**CI does not run this script.**
It runs on the scratch deployment [`lib/tmux-proof.sh`](./lib/tmux-proof.md#libtmux-proofsh) and [`lib/tmux-deployment.sh`](./lib/tmux-deployment.md#libtmux-deploymentsh) make, as [`multi-task-release.sh`](./multi-task-release.md#multi-task-releasesh) does, and reads the same inputs: the model route, the GitHub routes and the proof human.
A GitHub-hosted runner holds no secret, and the run needs the model route and the smoke repository's Apps.
`WORKFLOW_PRODUCTION_RELEASE_TREE` names a clean git checkout of the release under test, this checkout when unset; the run builds every binary and both plugins from it.
`WORKFLOW_PRODUCTION_EVIDENCE_DIR` names the evidence directory; by default it is a fresh one under `TMPDIR`.
Give the run a short `TMPDIR`: the daemon's tmux socket lies under it.

## The existing cases

The work of each run is real required work of existing cases, never a task made up for the run.
Before it files any issue, the person commits each file the work changes, at the commit before its case's fix, under `cases/<project>/` of the smoke repository's `main`, through a pull request of a branch of the run's own that it merges once `main`'s required check passes:

- INFRA-8905's defect 395 (`rule-13`): `check-ci-images.sh` numbers two rules 12, and the tar-stage rule becomes 13 in its rule list, its comment, its two test case names and the worker-image note; and its defect 328 (`readers`): `ci-job-targets.md` names the third test that reads a change-base repository.
  Both are cybermonklabs/legion#11590's, at its base `1de0e61`.
  The two notes are read from that commit and seeded under `cases/<project>/docs/` in the smoke repository.

- INFRA-3149's cache-superseded defect (`maintenance-off`): `cache-superseded.sh` turns off git's automatic maintenance in the repository it fetches into, and its test checks the fetch's trace.
  It is #10972's, at its base `602387a`.

Each of the driver's own GitHub calls, which seed the cases, clean up the seed, read the merges the stop waits on and capture the run's pull requests, may take 120 s, the bound of [`lib/workflow.sh`](./lib/workflow.md#libworkflowsh)'s `gh_bounded`.
A `gh` that mints a token on each call can take more than a minute on a busy machine.
A call that fails names what `gh` wrote to stderr, or that `gh` gave no answer within 120 s, and does not say that GitHub answered.
The driver writes each request body to a file before it calls `gh`, and reads each answer after `gh` returns, so a failure of `git`, of `jq` or of `gh` is named as itself.

Each issue's Verification document holds the check of its work: the commands that fail at the case's base and pass at its fix, which the tester runs at the head it tests and records with `dispatch result`.
The deployment's instructions give each agent the fixture, and each spec gives its plan as `plan_task` blocks its managing architect registers as written.
Each plan is in task form, one role a task: `readers` is an `implementer` task with a `readers-test` `tester` that needs and attests it; `rule-13` and `maintenance-off` each add an `-accept` task, `role="acceptance" agent="owner"`, that needs the test.
The defects plan of the takeover and subset gives `rule-13` and `readers` each an `implementer` with `merges="false"` (in the subset both with `agent="k"`, so one agent runs them one at a time), a `checks` `joiner` that needs both and merges their joined work, a `checks-test` `tester` that needs `checks` and attests all three, and a `checks-accept` owner acceptance that needs the test.
A merge needs a test or review that attests each task it holds, so the tester attests the two defect tasks as well as the joiner.

## The operations

- `take-in`: the person files the adopted issue (`readers`) in triage with no label and no parent, unplanned and unclaimed, and the enclosing issue (`rule-13`), whose spec tells its architect to take the adopted issue into its tree as a child, give it its plan and start it.
  The run captures `before`, then the person starts the enclosing issue.
  The driver then waits for Dispatch's answer to the architect's own child release (its status write to `todo`) on its pane's credential (`shared-token`, or `broker-token:<writer>` when each pane has its own Dispatch session from the token broker), with the architect's session as caller.
  The issue route also carries title and parent writes, and Dispatch refuses a parent write with the same code, so a request line alone does not name a status write.
  Dispatch permits the release where it proves the managing architect (a `daemon_proven` role holder): the child's first `todo` event names an architect session as its actor, and that session has a 2xx answer on the child on its pane's credential.
  Dispatch refuses it where it cannot prove the pane's managing architect: the child has no `todo` event, and an architect claim's transcript holds a tool call that names the child and `todo` whose result is Dispatch's refusal of a status write of the child (`<child> stays triage: …`), with that claim session's 403 `STATUS_WRITE_NOT_PERMITTED` on the child logged between the call and its result (any other 403 on the route, such as `LEGION_LABEL_NOT_PERMITTED`, is not that answer).
  A `todo` event of another actor first fails the run.
  The release may come from a later session of the managing architect than the one that took the child in.
  The driver captures the answer, with the session's request lines and the `todo` event, or the tool call and its refusal, in `transition/child-release.json`, and the judge checks that capture with the registered plan: Dispatch's `plan.recorded` event of the plan in force; on a refusal, the child unstarted in `triage`, before the person moves it to `todo`; on a permitted release, the one `todo` event by that session, after the `plan.recorded` event, with no step of the child started before the `todo` event, which Dispatch commits before it answers.
  The final judge checks one release of the child, after the take-in receipt and the `plan.recorded` event: by the person who filed it, after the refusal, or the architect's `todo` event of the transition; and that no step of the child started before that release.
  Both the capture and judge read the request's own fields in structured JSON or legacy slog text.

- `takeover`: the person files and starts the adopted issue (`rule-13`, `readers` and the `checks` joiner that needs both), whose spec says the person decided another tree takes it over and tells its architect to acknowledge that takeover.
  Once its plan is in force and a worker's step runs, the run captures `before`, and the person files and starts the enclosing issue (`maintenance-off`), whose spec tells its architect to take the adopted issue over as its child.

- `subset`: the person files and starts the enclosing issue (`maintenance-off`) and the adopted issue (`rule-13` and `readers`, which share one implementer agent, and the `checks` joiner, which needs both).
  The first implementer holds its handoff until Dispatch records the subset claim, so the other defect task cannot start on the source's shared agent.
  The person reads which defect task is waiting, moves the adopted issue under the enclosing one, captures `before`, and tells the enclosing architect to claim the waiting task.

Each run records the operation's receipt on the adopted issue in Dispatch (`taken-in`, `taken-over` or `claimed`) and captures `transition`.
For a subset, Dispatch records a reservation rather than updating the issue, so the driver waits for that reservation before releasing the shared implementer's handoff.
It captures `end` when Dispatch shows the state the judge needs: its workflow read (`GET /api/v2/issues/{key}/workflow`) records merged pull requests of the adopted issue, all in the run's repository, the newest of them by GitHub's merge time has a tester pass of each fixture check at its head, its checks (`GET /api/v2/issues/{key}/checks`) compare each of those checks with nothing for `no_github_reader` with an `unknown` pass, and its close read (`GET /api/v2/issues/{key}/close`) holds each of them under `CLOSE_CHECK_PENDING`.
The daemon's own phase is not read: under a task-form plan the daemon asks Dispatch to close and takes `CLOSE_CHECK_PENDING` as an answer, with no `verifying` phase of its own.
The stop waits until GitHub shows every recorded merge as a merged pull request with the same repository, number, base (`main`), head and merge commit, from the adopted issue's branch; it also waits while two of them share the newest merge time from different heads.
It keeps GitHub's answer for a pull request once that answer matches Dispatch's record, reads one that does not match again at most every 30 s, and writes each GitHub read that fails or does not match, with the time, to `capture/close-stop-github.log`.
Once every other condition holds, it lists the 100 most recently updated closed pull requests into `main` and waits while GitHub shows a merge from the adopted issue's branch that Dispatch's workflow read does not record, as the judge requires; a list read that fails or answers no list is logged there too, and read again at most every 30 s.
If Dispatch's close read of the adopted issue answers `closed` first, the run fails at once and prints that answer.
If the 7200 s wait runs out, the run captures `timeout` before it fails, so the evidence holds Dispatch's last answers.
Scratch Dispatch holds no GitHub reader, neither an App key nor a broker-backed reader, to compare those results against the merge, so a passing rehearsal does not say the issue reached `done`.
The daemon serves no close wait of its own: Dispatch verifies the close, so the run reads why the issue stays open from Dispatch alone.

The take-in rehearsal reports who released the child: `released by the architect: Dispatch permitted its child status write on its pane's credential`, or `released by the person: Dispatch refused the architect's child status write on its pane's credential (STATUS_WRITE_NOT_PERMITTED)`.
A release by the person is not evidence that the architect can release the child under tmux.
Staging checks that role's release with a proven credential and uses Dispatch's own repository reads to verify the standing passes and close order for all three operations.

### Pinned release limitation

On [release `0f9587e9`](https://github.com/cybermonklabs/legion/commit/0f9587e91a0aaf0efbc52ff6caf48fde5daca1b1), an issue may merge only one task.
The release also [requires a pull request on implementer handoff](https://github.com/cybermonklabs/legion/blob/0f9587e91a0aaf0efbc52ff6caf48fde5daca1b1/packages/daemon/internal/api/handoff.go#L586-L589), [even for a task that does not merge](https://github.com/cybermonklabs/legion/blob/0f9587e91a0aaf0efbc52ff6caf48fde5daca1b1/packages/daemon/internal/api/handoff.go#L1005-L1037).
`readers` and `rule-13` have real repository work, but `checks` is the task that merges it in the takeover and subset plans.
The extra pull requests show the pinned release's R12 gap, not a passing result.
[#11871](https://github.com/cybermonklabs/legion/pull/11871) carries the separate proof for handoff without a pull request.
An operational verdict from this driver does not prove that rule on the pinned release.

## The captures and the judge

Each capture (`capture/<label>/`) holds the project's issues, the daemon's state, the operator's claims list, the sessions of each issue's architect, the operations' tool calls from the run's transcripts, and, for each issue the person filed, its Dispatch issue, events, step records, the blocks of each plan document its step records name (`plan-blocks.json`, from `GET /api/v1/artifacts/{id}/versions/{v}?blocks=true&task-identities=true`), check results, attestations and role holders, Dispatch's checks (`checks.json`), its close read (`close.json`) and its workflow read (`workflow.json`); `end` adds the run's pull requests with their repository, base, head, merge time and commits, and fails without a file when GitHub lists a pull request with no commits or answers for one with something other than that pull request of the run's repository, or with a merged pull request that lacks its merge time or merge commit.
The daemon keeps no plan record of a task-form plan, so the judge reads each plan from Dispatch: the tasks of the plan in force are the step records' tasks that the workflow read's plan names (a historical task can hold a plan `document` too), and a generated merge, retro or production task (`generated/<role>/<generation>/<block_id>`) maps to the plan task it serves through `plan-blocks.json`.
For a subset, `subset-receipts.json` holds the reservations from Dispatch's store.
The judge maps each reserved block id to its plan task and role through `end/<adopted>/plan-blocks.json`, requires those tasks to be the run's claimed tasks, and compares them to Dispatch's step records: each claimed task ran a step of its plan role after the receipt, on a launch (session and agent) of a Dispatch attempt whose `team_issue` in `end/<adopted>/workflow.json` is the enclosing issue, and no agent or session that ran a claimed task ran an unclaimed one.
`end/takeover-records.json` holds the daemon's settled takeover and its acknowledged sessions.
The judge compares those sessions to the recorded tool acknowledgment.
The full staging capture uses these same reservation records.
A source that does not answer leaves no file, and the judge names it.

`judged` runs [`workflow-production-judge.ts`](../workflow-production-judge.ts) with `--rehearsal` on the captured prefix.
Each applicable control must fail at its named check before the unmodified capture can pass:

| control | it must fail at | what it changes |
| :--- | :--- | :--- |
| `missing-claim` | `operation-receipt` | drops the receipt of the claim or handover: the record before the operation proves no new claim, handover or execution |
| `new-attempt` | `executes-once` (take-in), `attempts-retained` (takeover), `who-ran-it` (subset) | adds a duplicate passing step, cancels the retained step and appends a new passing attempt, or gives a claimed step to the source's own agent |
| `unrelated-pass` | `no-github-reader` (rehearsal), `verified` (full staging capture) | moves the adopted issue's tester passes, or its standing passes in staging, onto an unrelated issue |

The rehearsal's last check, `no-github-reader`, needs all of these:

- Dispatch's workflow read records the adopted issue's merges.
  GitHub shows each recorded merge with the same repository, number, base, head and merge commit, from the adopted issue's branch into `main`, and Dispatch records every merge GitHub shows from that branch.

- The newest of those merges by GitHub's merge time has a tester pass of each fixture check at its head.
  Two merges at the same time from different heads fail the check, since which is newest is unknown.

- Dispatch's checks compare each of those checks with nothing for `no_github_reader`, with an `unknown` pass.

- The adopted issue's close read holds them under `CLOSE_CHECK_PENDING`.

- The enclosing issue's close read names the adopted issue under `CLOSE_CHILD_OPEN`.

`views` needs the daemon's state at its snapshot to hold the adopted issue in the enclosing issue's tree, or in its own tree for a subset, and Dispatch's plan tasks at that snapshot to be the plan document's tasks and the plan tasks at `end`.

The full judge, without `--rehearsal`, checks each operation's standing passes at its own merge and the enclosing issue's close after them.

## The identity and composed-workflows controls

`--controls` runs the identity control in this driver and 13 controls from the release's [`composed-workflows.sh`](./composed-workflows.md#composed-workflowssh):

- Unplanned takeover: `exclusive-ownership`, `plan-before-start`, `silent-holder`, `live-manager`.

- Handover: `fresh-adoption`, `management-fence`,
  `skip-acknowledgement`, `forget-skipped`.

- Subset: `issue-wide`, `both-schedulers`, `stale-completion`,
  `parent-approval`, `access-bypass`.

Run the controls in a build Job with a clean release checkout, Go, Bun, Git, Jujutsu, jq, tar, awk, Python, and the PostgreSQL client and libpq.
The wrapper installs the release's locked Bun dependencies before running its controls.
Set `LEGION_TEST_PG_DSN` to the Job's isolated loopback PostgreSQL server with pgvector and a role that can create and drop databases.
When that setting is absent, the wrapper refuses by name; a process of a Legion role drops it, so the controls do not run there.

Set `WORKFLOW_PRODUCTION_IDENTITY_CAPTURE` to the capture of a real containing merge while the production check is still pending.
The identity control first checks that the original work merged and that both issues are open.
It then puts a passing step under a new canonical issue key instead of the original, as the pinned release cannot restore the parent-proxy start path.
The original-work check must refuse the copy.
Separately it marks the child done without adding a production pass, and the open-issue check must refuse that close.
These mutations change only the judge's in-memory capture.
Staging's `t-tree-close` runs the control.
The single-node operations do not run it.

The controls checkout can differ from the release used for the tmux rehearsals.
It must still accept every listed control and honor the same receipt contract.
Fix any fixture or mutation that fails before its behavioral assertion, then rerun the control; a plan refusal, build failure, or timeout does not prove the mutation was caught.
The separate readers controls are not part of this run.

Each release row requires exit zero and `checks/control-<name>/control.json` with the matching control name and behavioral assertion, `complete: true`, and a positive integer `failing_status` from the changed run.
The identity row requires a receipt that names both observed refusals.
An unknown control, a nonzero exit, or a missing or invalid receipt fails that row.
The wrapper still runs the remaining controls and records every row in `outcomes.txt`.
Text in `logs/control-<name>.log` cannot pass a row.

## Evidence and teardown

The evidence directory holds `transcript.log`; `release.txt`; `issues.txt`, the keys the person filed; `capture/`; `checks/judge/`, the judge's output for each control and for the run; `outcomes.txt`; `github-deliveries.log` and `github-relay-errors.log`; `logs/`; `model-gateway/`; and `transcripts/`.
The `EXIT` trap is [`lib/tmux-proof.sh`](./lib/tmux-proof.md#libtmux-proofsh)'s; the case files stay under `cases/<project>/` on the smoke repository's `main`, which no later run reads.
