# workflow-production.sh

- `workflow-production.sh`

  a real Go daemon built from the release under test takes work into a running workflow on tmux, with real Oh My Pi agents on a model route, a scratch Dispatch written by the person through the release's own `dispatch` CLI, and the real smoke repository, in one of three operations a run:
  an architect takes in and plans an unclaimed issue, a manager takes over planned, running work and keeps it, or a team claims one ready task of a child whose own team runs the rest.
  The run judges each operation from Dispatch's, the daemon's and GitHub's own records, captured before the operation, once its Dispatch receipt is in and at the end, with the judge's controls first.
  Devbox, from the operator's own session, or Legion issue pod

```sh
git worktree add --detach <dir> <commit>     # the release under test; unset, this checkout
WORKFLOW_PRODUCTION_RELEASE_TREE=<dir> \
WORKFLOW_PRODUCTION_DISPATCH_APP_CONFIG=<owner-only app.json for the smoke repository> \
LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_ANTHROPIC_KEY_FILE=<0600 file holding the gateway key> \
LEGION_E2E_MODEL_BASE_URL=<gateway base URL> LEGION_E2E_MODEL=anthropic/<id the gateway serves> \
  bash scripts/e2e/workflow-production.sh --operation take-in     # → "workflow production take-in e2e: PASS", exit 0
WORKFLOW_PRODUCTION_RELEASE_TREE=<dir> bash scripts/e2e/workflow-production.sh --controls     # → "workflow production controls e2e: PASS"
```

**CI does not run this script.**
It runs on the scratch deployment [`lib/tmux-proof.sh`](./lib/tmux-proof.md#libtmux-proofsh) and [`lib/tmux-deployment.sh`](./lib/tmux-deployment.md#libtmux-deploymentsh) make, as [`multi-task-release.sh`](./multi-task-release.md#multi-task-releasesh) does, and reads the same inputs: the model route, the GitHub routes and the proof human.
A GitHub-hosted runner holds no secret, and the run needs the model route and the smoke repository's Apps.
For merge verification, `WORKFLOW_PRODUCTION_DISPATCH_APP_CONFIG` names an owner-only Dispatch `app.json` with the client ID and private key of a read-only App installed on the smoke repository.
The driver links that file into the scratch Dispatch home and checks the installation over the real GitHub API.
Without it, an operation can reach its receipt, but scratch Dispatch cannot verify a merge and the run cannot prove completion.
`WORKFLOW_PRODUCTION_RELEASE_TREE` names a clean git checkout of the release under test, this checkout when unset; the run builds every binary and both plugins from it.
`WORKFLOW_PRODUCTION_EVIDENCE_DIR` names the evidence directory; by default it is a fresh one under `TMPDIR`.
Give the run a short `TMPDIR`: the daemon's tmux socket lies under it.

## The existing cases

The work of each run is real required work of existing cases, never a task made up for the run.
Before it files any issue, the person commits each file the work changes, at the commit before its case's fix, under `cases/<project>/` of the smoke repository's `main`, through a pull request of a branch of the run's own that it merges once `main`'s required check passes:

- INFRA-8905's defect 395 (`rule-13`): `check-ci-images.sh` numbers two rules 12, and the tar-stage rule becomes 13 in its rule list, its comment, its two test case names and the worker-image note; and its defect 328 (`readers`): `ci-job-targets.md` names the third test that reads a change-base repository.
  Both are cybermonklabs/legion#11590's, at its base `1de0e61`.

- INFRA-3149's cache-superseded defect (`maintenance-off`): `cache-superseded.sh` turns off git's automatic maintenance in the repository it fetches into, and its test checks the fetch's trace.
  It is #10972's, at its base `602387a`.

Each issue's Verification document holds the check of its work: the commands that fail at the case's base and pass at its fix, which the tester runs at the head it tests and records with `dispatch result`.
The deployment's instructions tell each agent the facts of the deployment, and each spec gives its plan as `plan_task` blocks its managing architect registers as they stand; nothing else of any agent's work is scripted.

## The operations

- `take-in`: the person files the adopted issue (`readers`) in triage with no label and no parent, unplanned and unclaimed, and the enclosing issue (`rule-13`), whose spec tells its architect to take the adopted issue into its tree as a child, give it its plan and start it.
  The run captures `before`, then the person starts the enclosing issue.

- `takeover`: the person files and starts the adopted issue (`rule-13`, `readers` and a `checks` task that needs both), whose spec says the person decided another tree takes it over and tells its architect to acknowledge that takeover.
  Once its plan is in force and a worker's step runs, the run captures `before`, and the person files and starts the enclosing issue (`maintenance-off`), whose spec tells its architect to take the adopted issue over as its child.

- `subset`: the person files and starts the enclosing issue (`maintenance-off`) and the adopted issue (`rule-13` and `readers`, which share one implementer, and `checks`, which needs both).
  The first implementer holds its handoff until Dispatch records the subset claim, so the other defect task cannot start on the source's shared agent.
  The person reads which defect task is waiting, moves the adopted issue under the enclosing one, captures `before`, and tells the enclosing architect to claim the waiting task.

Each run then waits for the operation's receipt on the adopted issue in Dispatch (`taken-in`, `taken-over` or `claimed`), captures `transition`, waits for the enclosing issue to stand `done` (`enclosing-done`), and captures `end`.

## The captures and the judge

Each capture (`capture/<label>/`) holds the project's issues, the daemon's state, the operator's claims list, the sessions of each issue's architect, the operations' tool calls from the run's transcripts, and, for each issue the person filed, its Dispatch issue, events, step records, check results, attestations and role holders; `end` adds the run's pull requests with their commits.
A source that does not answer leaves no file, and the judge names it.

`judged` runs [`workflow-production-judge.ts`](../workflow-production-judge.ts) three times as controls, each of which must fail at its own check, and then once on the capture as it is, which must pass:

| control | it must fail at | what it changes |
| :--- | :--- | :--- |
| `missing-claim` | `operation-receipt` | drops the receipt of the claim or handover: the record before the operation proves no new claim, handover or execution |
| `new-attempt` | `executes-once` (take-in), `attempts-retained` (takeover), `who-ran-it` (subset) | adds a second execution of a step, replaces the attempt that ran before the takeover, or gives a claimed task's step to the source's own agent |
| `unrelated-pass` | `verified` | moves the adopted issue's standing pass onto an unrelated issue |

The judge's checks: the operation's receipt, its session and its tree; the new ownership; no copied task or issue; retained attempts and worker sessions; one execution of each step; who ran each step; the adopted issue's merge; its own passes at its own merge; the enclosing issue's close after them; the parent's and the child's views of the same work; and, for a subset, the source's open status while its own work runs.

## The composed-workflows controls

`--controls` runs, on a Postgres of the run's own, each control the release's [`composed-workflows.sh`](./composed-workflows.md#composed-workflowssh) holds for its identity, unplanned-takeover, handover and subset cases, read from that script's own table, and holds that each observed its required behavioral failure.

## Evidence and teardown

The evidence directory holds `transcript.log`; `release.txt`; `issues.txt`, the keys the person filed; `capture/`; `checks/judge/`, the judge's output for each control and for the run; `outcomes.txt`; `github-deliveries.log` and `github-relay-errors.log`; `logs/`; `model-gateway/`; and `transcripts/`.
The `EXIT` trap is [`lib/tmux-proof.sh`](./lib/tmux-proof.md#libtmux-proofsh)'s; the case files stay under `cases/<project>/` on the smoke repository's `main`, which no later run reads.
