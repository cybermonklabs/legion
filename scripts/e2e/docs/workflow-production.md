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
WORKFLOW_PRODUCTION_RELEASE_TREE=<dir> bash scripts/e2e/workflow-production.sh --controls     # → "workflow production controls e2e: PASS"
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

- INFRA-3149's cache-superseded defect (`maintenance-off`): `cache-superseded.sh` turns off git's automatic maintenance in the repository it fetches into, and its test checks the fetch's trace.
  It is #10972's, at its base `602387a`.

Each issue's Verification document holds the check of its work: the commands that fail at the case's base and pass at its fix, which the tester runs at the head it tests and records with `dispatch result`.
The deployment's instructions give each agent the fixture, and each spec gives its plan as `plan_task` blocks its managing architect registers as written.

## The operations

- `take-in`: the person files the adopted issue (`readers`) in triage with no label and no parent, unplanned and unclaimed, and the enclosing issue (`rule-13`), whose spec tells its architect to take the adopted issue into its tree as a child, give it its plan and start it.
  The run captures `before`, then the person starts the enclosing issue.
  After Dispatch refuses the architect's child release on a shared tmux credential, the driver captures the refusal and the registered plan, then uses the same person's credential to move the child to `todo` once.

- `takeover`: the person files and starts the adopted issue (`rule-13`, `readers` and a `checks` task that needs both), whose spec says the person decided another tree takes it over and tells its architect to acknowledge that takeover.
  Once its plan is in force and a worker's step runs, the run captures `before`, and the person files and starts the enclosing issue (`maintenance-off`), whose spec tells its architect to take the adopted issue over as its child.

- `subset`: the person files and starts the enclosing issue (`maintenance-off`) and the adopted issue (`rule-13` and `readers`, which share one implementer, and `checks`, which needs both).
  The first implementer holds its handoff until Dispatch records the subset claim, so the other defect task cannot start on the source's shared agent.
  The person reads which defect task is waiting, moves the adopted issue under the enclosing one, captures `before`, and tells the enclosing architect to claim the waiting task.

Each run records the operation's receipt on the adopted issue in Dispatch (`taken-in`, `taken-over` or `claimed`) and captures `transition`.
For a subset, Dispatch records a reservation rather than updating the issue, so the driver waits for that reservation before releasing the shared implementer's handoff.
It captures `end` when the adopted issue has merged, the tester has recorded passes, and the daemon's merge verification reports `repository_unreadable`.
Scratch Dispatch has no GitHub App to compare those results against the merge, so a passing rehearsal does not say the issue reached `done`.

The take-in rehearsal also reports `released by the person: the architect's own release under tmux waits for the per-pane identity PR`.
That release is not evidence that the architect can release the child under tmux.
Staging checks that role's release with a proven credential and uses Dispatch's own repository reads to verify the standing passes and close order for all three operations.

## The captures and the judge

Each capture (`capture/<label>/`) holds the project's issues, the daemon's state, the operator's claims list, the sessions of each issue's architect, the operations' tool calls from the run's transcripts, and, for each issue the person filed, its Dispatch issue, events, step records, check results, attestations and role holders; `end` adds the run's pull requests with their commits.
For a subset, `subset-receipts.json` holds the reservations from Dispatch's store, and `end/subset-agent-bindings.json` holds the claimed plan steps from the daemon's store.
Both stores are read without writing them.
The judge matches the reservation's operation, canonical block and assigned name to the actual claim token and session in each Dispatch step record.
The full staging capture uses these same reservation and binding records.
A source that does not answer leaves no file, and the judge names it.

`judged` runs [`workflow-production-judge.ts`](../workflow-production-judge.ts) with `--rehearsal` on the captured prefix.
Each applicable control must fail at its named check before the unmodified capture can pass:

| control | it must fail at | what it changes |
| :--- | :--- | :--- |
| `missing-claim` | `operation-receipt` | drops the receipt of the claim or handover: the record before the operation proves no new claim, handover or execution |
| `new-attempt` | `executes-once` (take-in), `attempts-retained` (takeover), `who-ran-it` (subset) | adds a duplicate passing step, replaces the retained attempt, or gives a claimed step to the source's own agent |
| `unrelated-pass` (full staging capture) | `verified` | moves the adopted issue's standing pass onto an unrelated issue |

The full judge, without `--rehearsal`, checks each operation's standing passes at its own merge and the enclosing issue's close after them.

## The composed-workflows controls

`--controls` runs, on a Postgres of the run's own, each control the release's [`composed-workflows.sh`](./composed-workflows.md#composed-workflowssh) holds for its identity, unplanned-takeover, handover and subset cases, read from that script's own table, and holds that each observed its required behavioral failure.

## Evidence and teardown

The evidence directory holds `transcript.log`; `release.txt`; `issues.txt`, the keys the person filed; `capture/`; `checks/judge/`, the judge's output for each control and for the run; `outcomes.txt`; `github-deliveries.log` and `github-relay-errors.log`; `logs/`; `model-gateway/`; and `transcripts/`.
The `EXIT` trap is [`lib/tmux-proof.sh`](./lib/tmux-proof.md#libtmux-proofsh)'s; the case files stay under `cases/<project>/` on the smoke repository's `main`, which no later run reads.
