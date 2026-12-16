# three-task-tmux.sh

- `three-task-tmux.sh`

  One issue of a plan of three tasks, run by real agents on a real model, through every step to the merge of its one merging pull request on a real GitHub repository and to the issue's close, on one machine.
  The two implementing tasks run at one time, each in its own working copy; the third task needs both, tests and reviews their joined work, and is the one task that merges.
  Nothing steers the issue's agents: each works from its own role prompt and the issue's own text.
  Devbox, from the operator's own session

```sh
LEGION_E2E_REPO=<owner/name> \
LEGION_E2E_ANTHROPIC_KEY_FILE=<0600 file holding the model endpoint's key> LEGION_E2E_MODEL_BASE_URL=<Anthropic-compatible gateway> \
LEGION_E2E_REVIEW_APP_ID=<the review App's id> LEGION_E2E_REVIEW_APP_PROFILE=<its broker github-app profile> \
  bash scripts/e2e/three-task-tmux.sh     # → "three-task e2e: PASS", exit 0
THREE_TASK_STAGE=rig … bash scripts/e2e/three-task-tmux.sh   # the rig and the relay's signature check alone, no model
```

The key file may come from a secret store whose client puts the key in one command's environment, as [`claude-backend-tmux.md`](./claude-backend-tmux.md) shows: write it to a 0600 file that a subshell's `EXIT` trap removes.

**CI does not run this script.** Every role runs a real model, which needs a secret no hosted proof may hold, and the run merges a pull request into the repository it names.

## What runs

The rig is the run's own: the Go daemon on the tmux runtime, the Envoy listener and Dispatch, built from this checkout, on Postgres and NATS containers ([`lib/rig.sh`](./lib/rig.md#librigsh)).
Every Oh My Pi role (the architects, both implementers, the tester, the reviewer, the merger) runs the model [`lib/install-key-file-model-route.sh`](./lib/install-key-file-model-route.md#libinstall-key-file-model-routesh) names, through the endpoint `LEGION_E2E_MODEL_BASE_URL` names.
`legion.yaml` gates no design step (the architect's `register_gate` opens the gate at once), opens no production check (`production_check: "off"`: the repository deploys nothing), and holds two admission slots.

Legion's two role Apps each take their installation tokens from a broker github-app profile, through a `token_command`: the implement App from `LEGION_E2E_IMPLEMENT_APP_SECRET` ([`lib/github-apps.sh`](./lib/github-apps.md#libgithub-appssh) defaults) and the review App from `LEGION_E2E_REVIEW_APP_PROFILE`.
The review App must be another App than the implement App: GitHub refuses an approval from the account that opened the pull request, and the merging task's pull request is opened by the implement App.
Both Apps are proved from their own tokens before the run writes anything (`check_github_apps`).

Two programs of `packages/envoy/internal/testnats/cmd/githubrelay` stand in for what one machine lacks:

- `githubrelay relay`: GitHub's webhooks cannot reach the machine.
  The relay reads the repository through GitHub's API every 15 s, with conditional requests, and turns each change to a pull request of the run's project, its reviews, its check runs and suites, and the run's branches into the delivery GitHub sends for it, signed with the run's own secret and posted to the listener's real `/webhook/github` route.
  From that route inward every part is the one a deployment runs: the signature check, the envelopes, the CI store and its summary loop, NATS, and the daemon's GitHub consumer.
  It stops reading GitHub until the reset once the installation's remaining budget falls under 2,000 calls.
- `githubrelay front`: Dispatch reads GitHub only through a GitHub App.
  The front stands at `DISPATCH_GITHUB_API_BASE` on loopback for a throwaway App key Dispatch signs with, answers the App's own routes, hands out a real installation token of the review App's profile, and forwards every read to GitHub. It forwards no write.

## The run

1. `relay-signature` (P0): the listener answers a ping signed with the run's secret 200 and one signed with another secret 401.
2. `control-plan-refusal` (P1, the live negative control): a control issue whose `plan.md` holds two tasks that need nothing of each other and each merge.
   Its architect gives that plan with `register_plan`, and the check reads the daemon's own refusal sentence in the architect's session.
   The control issue then goes to `backlog`.
3. `issue`: the issue is created as the Dispatch person `smoke`, with no label, then set `todo` with the `legion` label.
4. `watch`: every 10 s the run reads `legion state --json` and writes each change of the issue's phase, gate and tasks into the timeline (`records/timeline.txt`) and a copy of the state into `state/`; every 60 s it reads the run's pull requests and the issue's Dispatch status; every 120 s it sums the model spend the run's own sessions record (`usage.cost.total`) and stops the run past `THREE_TASK_SPEND_CAP_USD`.
   It stops with a failure when the issue runs tasks other than the plan's three (the plan was not the first one Legion held), when a pane names an endpoint outside the rig, when the daemon exits, or after five hours.
5. `records`: Dispatch's `steps`, `results`, `read --all-events`, the plan and `close-wait.md`; `legion state` and `legion claims list`; each pull request with its commits, checks, reviews and comments; the run's branches; the daemon's processed GitHub events; the listener's GitHub lines; the relay's delivery log.
6. `checks`, each `ok`, `FAIL` or `UNKNOWN`, where an empty read is never `ok`:
   P1 refusal, P2 plan first (three tasks, no planner run), P3 the two implementing tasks running at one time, P5 the merging task's pull request opened by the implement App with its title and a passing `gate`, P6 the review App's approval at that pull request's final head, P7 its merge by the implement App and each implementing pull request closed with `Merged in #<n>.`, P8 the event path (stored envelopes, the relay's review and close deliveries, the daemon's processed GitHub events), P9 the issue `done` in Dispatch.

The teardown stops every process that carries the run's mark, closes the run's open pull requests (none that merged) and deletes every branch `legion/<project>-…` on the repository, after the records are written.
The run's default branch must not already hold the issue's change: a run after a merge would have no work, so the prerequisites refuse it.
