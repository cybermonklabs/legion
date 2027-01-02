# multi-task-release.sh

- `multi-task-release.sh`

  a real Go daemon built from the release under test drives two trees of a scratch Dispatch to done on tmux, with real Oh My Pi agents on a model route and the real smoke repository, and the run judges each step through the daemon's state route, `legion claims list`, the scratch Dispatch's JSON API and GitHub's API:
  an issue of nine tasks whose plan merges twice, joins its tester and reviewer and ends with its owner's acceptance, and a parent with two children, which shows the parent-status rule, the managing architect's start of a child in Dispatch and a tree that stops at its root's done and then lingers for `linger_hours`.
  Devbox, from the operator's own session, or Legion issue pod

```sh
git worktree add --detach <dir> <release tag or commit>     # the release under test; unset, this checkout
MULTI_TASK_RELEASE_TREE=<dir> \
LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_ANTHROPIC_KEY_FILE=<0600 file holding the gateway key> \
LEGION_E2E_MODEL_BASE_URL=<gateway base URL> LEGION_E2E_MODEL=anthropic/<id the gateway serves> \
  bash scripts/e2e/multi-task-release.sh     # → "multi-task release e2e: PASS", exit 0
```

**CI does not run this script.**
It runs on the scratch deployment of [`lib/tmux-deployment.sh`](./lib/tmux-deployment.md#libtmux-deploymentsh):
scratch Postgres and NATS, the listener and Dispatch, Legion's role Apps on the key route or the proxy route, the proof human, and the watcher that holds every pane's endpoints to the rig before it registers.
Run inside a Legion role's process, as in an issue pod, it first drops that role's own environment (`drop_role_environment`).
Every agent of this run is an Oh My Pi pane.
These inputs choose the model route, the route to GitHub and the proof human:

- `LEGION_E2E_MODEL_ROUTE=gateway`: the Hawk model gateway, with `LEGION_E2E_MODEL_GATEWAY_URL` and `hawk-token` on `PATH` ([`lib/install-model-gateway.sh`](./lib/install-model-gateway.md#libinstall-model-gatewaysh)).

- `LEGION_E2E_MODEL_ROUTE=key-file`: `LEGION_E2E_ANTHROPIC_KEY_FILE`, a 0600 file holding the key of the endpoint `LEGION_E2E_MODEL_BASE_URL` names, Anthropic's own when unset ([`lib/install-key-file-model-route.sh`](./lib/install-key-file-model-route.md#libinstall-key-file-model-routesh)).
  The file is read at each call, so a key the caller rewrites in place, such as a token it refreshes, reaches a pane at its next call after a refusal.
  `LEGION_E2E_MODEL` (optional) names the one model every role runs, as `anthropic/<id>`, for an endpoint whose Claude ids are not Anthropic's.

- `LEGION_E2E_REVIEW_APP_KEY_COMMAND`: shell text that prints the review App's PEM private key on stdout, which takes the key route where it is set.
  Unset, the run takes the proxy route, where both roles act as the implement App and every GitHub call made with a role's credential goes through the secrets broker's airlock proxy.
  [`lib/github-apps.sh`](./lib/github-apps.md#libgithub-appssh) describes both routes and the other App inputs.

- `LEGION_E2E_PROOF_HUMAN_SECRET` (optional): the broker proxy profile of the proof human's App, where the caller's `gh` is not the proof human, as in an issue pod ([`require_proof_human`](./lib/workflow.md#libworkflowsh)).

`MULTI_TASK_EVIDENCE_DIR` names the evidence directory; by default it is a fresh one under `TMPDIR`.
The run's work directory is under `TMPDIR` too, and the daemon's tmux server listens on a socket there, whose path holds at most 107 bytes:
`prerequisites` refuses a `TMPDIR` too deep for it, naming the path, so give the run a short one.

Postgres is a private cluster of the checkout's `packages/daemon/docker/legion-testpg`, on a socket in the run's work directory alone (with `psql`, which creates its `dispatch` database and reads the daemon's database there), and NATS is the nats-server `packages/envoy/go.mod` pins, built for the run and started with `-p -1`, so the kernel chooses its port, which the run reads from the server's log.
Neither is a container: a test must not publish a host port that Docker chooses.
`prerequisites` refuses, by name, a host where `legion-testpg check` finds no PostgreSQL server, no `en_US.UTF-8` locale, no pgvector or no pg_textsearch.
Without `PGBIN`, `legion-testpg` looks under `/usr/lib/postgresql`, where a Legion pod has PostgreSQL.
Elsewhere, set `PGBIN` to a PostgreSQL 18 bin directory with pgvector and pg_textsearch, such as the directory of the Bazel-fetched `//bazel/postgres:bin_postgres`.

## The release under test

`MULTI_TASK_RELEASE_TREE` names a git checkout of the release under test: a published tag's commit or any other.
Unset, it is this checkout.
`prerequisites` refuses a tree that is no git checkout, one whose tracked files have changes, and one that holds no `.omp-pin`, no `scripts/e2e/lib/install-plugin-profile.sh` and no daemon, Dispatch or listener command.
The run builds `legion` and, if the release has `cmd/legiond`, builds `legiond` beside it.
An older release starts its daemon in `legion` itself.
The run also builds the listener, Dispatch (with `-tags testhooks`) and `fixturebuckets` from that tree.
It packs both Oh My Pi plugins with that tree's own `lib/install-plugin-profile.sh` and runs the Oh My Pi build its `.omp-pin` names.
The evidence keeps the release commit, its tags and the verified build stamps of `legion`, `legiond` when built, the listener and Dispatch in `release.txt` ([`lib/built-from.sh`](./lib/built-from.md#libbuilt-fromsh)).
This checkout's script and libraries drive it, so one harness judges every release by the same checks:
main, the release before the one that carries a feature, and that release.
Dispatch starts with the run's project in `DISPATCH_PARENT_STATUS_RULE_PROJECTS`, as a project's move to the release that carries the parent-status rule lists it;
a release that reads no such setting ignores it.
Dispatch also starts with `DISPATCH_CREATE_HELD_PLAN_FIELDS=on`, as a deployment runs it once its daemon reads a plan task's `role`, `agent`, `model`, `fixes_defect` and `attests`.
The run's plans give their tasks `role`, `agent` and `attests`, and without the setting a release that holds those fields back refuses each plan.
A release that reads no such setting ignores it.

## GitHub's deliveries: a stand-in

The daemon learns that a pull request opened, moved its head, closed or merged from GitHub's webhook events, which GitHub delivers to Dispatch's GitHub App and the listener relays; no periodic pass of the daemon's makes up a missed merge event.
The scratch rig has no public webhook endpoint, so GitHub delivers it nothing, and without a stand-in an issue whose pull request merged stays in `merging` for good.
So the run starts [`lib/github-relay.ts`](./lib/github-relay.md#libgithub-relayts) once the daemon serves, as the proof human, for the run's own pull requests, those whose head branch starts `legion/<project>-`.
Every 15 s it posts their `pull_request` deliveries (`opened`, `synchronize` and `closed`) and the `check_run`, `workflow_run` and `check_suite` deliveries of their open heads to the run's own listener's `/webhook/github`, signed with the run's own webhook secret.
Each delivery and the listener's answer is a line of `relay.jsonl` in the evidence.
The relay stops with exit 3 when fewer than 5000 calls of the installation's hour are left; a relay that stops for any reason writes its exit and its last line to `pane-endpoint-violation.txt`, and the run fails at the next poll of any check.

Dispatch takes a pull request the listener stores only through its delivery intake, which runs only with a GitHub App.
Without one, Dispatch records no pull request, each implementer's report stays pending with `RUN_REPORT_PULL_IDENTITY_UNAVAILABLE`, and no task reaches its tester.
So the run makes a throwaway App key and starts [`lib/single-node-dispatch-github.ts`](./lib/single-node-dispatch-github.md#libsingle-node-dispatch-githubts) with its public half, and Dispatch starts with that key and `DISPATCH_GITHUB_API_BASE` pointed at the adapter.
The adapter reads the smoke repository as the implement App, and writes nothing.

A reviewing task waits for the CI of its head, which Dispatch reads from its CI record.
Where the release's `fixturebuckets` has `-ci-evidence`, the run provisions the CI copy and receipt streams with it, and the listener starts with `ENVOY_GITHUB_CI_COPIES=on`, so each of the relay's CI deliveries reaches that record.
A release whose `fixturebuckets` has no such flag runs without the streams, with a note.

The listener starts with its GitHub route on (`ENVOY_WEBHOOKS=github`, a secret of the run's own, and the review role's App as its verdict App).

On the proxy route, `LEGION_E2E_PROXY_TRANSPORT` says how the adapter reaches GitHub: `airlock` (the default) reads through the airlock proxy under `GITHUB_READ`, and `release` reads with the implement App's read release (`LEGION_IMPLEMENT_APP_READ`), as on the key route.
`release` is for a build-service pod whose `agent-secrets` releases installation tokens and which reaches GitHub with no HTTPS proxy; the run refuses it on the key route or with an HTTPS proxy set.

## The issues

The run's project is `MT<n>`, its default repository `sjawhar/legion-smoke`, whose `main` requires the `gate` check.
Each issue's work is files under `multi-task/<its key>/`.
The person files the four issues through Dispatch's API, then moves the two roots to `todo` and labels them `legion`, in that order.
Each spec gives the plan as `plan_task` blocks in a fenced block, and the deployment's instructions (`instructions.md`, which every pane reads) tell a root's architect to register its issue's blocks as they stand, and a parent's architect to give each child its plan while the child stands in `backlog`, since a child becomes eligible for admission once it stands in `todo` with its own `legion` label, and then runs the default steps where it holds no plan, so a child's own architect comes too late to plan it; they also say to post a refused plan's reasons on the issue in a comment that begins `Plan refused:` and change nothing, to change only files under the issue's directory, and to leave alone the status of a child the parent's spec leaves to the person.
Nothing else of any agent's work is scripted: each role does what its release's role text says.

Each `plan_task` is in task form: one `role`, its prerequisites in `needs`, the tasks a test or review judges in `attests`, and `merges` where a task merges by itself or not at all.
Each `needs` and `attests` names each task as Dispatch's block reference to it in `plan.md`, `dispatch://<key>/artifact/plan-md#b-<task>`, the one form Dispatch stores; the spec writes `<this issue's key>` in the key's place, and the instructions have the architect put the issue's key there.

- M, the issue of nine tasks:

  - `early`: `implementer`, with `merges="true"`, so it merges by itself; `early-test`, a `tester` that needs and attests it; and `early-accept`, an `acceptance` task with `agent="owner"` that needs `early-test`.
    A merge needs a test or review that attests each task it holds, and an owner's acceptance is neither, so `early` cannot merge without `early-test`.

  - `left` and `right`: `implementer` each, with `merges="false"`, each needing `early`.
    A task that is not a check or a joiner waits for the merge of a separately merging task it needs, so both start once `early` has merged, and then run at once.

  - `checks`: a `joiner` that needs `left` and `right`, with `merges="true"`: it joins their work on one branch and merges it.
    `checks-test` (`tester`) and `checks-review` (`reviewer`) each need `checks` and attest `left`, `right` and `checks`, so they judge the joined head at one time; `checks-accept`, an `acceptance` task with `agent="owner"`, needs both.
    On the proxy route both roles act as the implement App, and GitHub refuses that App's approval of its own pull request, so there the daemon's `legion.yaml` sets `review_on_github: comment` for the project: `checks-review` posts a `COMMENT` review and gives its pass or fail to Dispatch.
    A release that refuses the key with `comment is refused by this release` (those from #9843 until #13801, such as c53f728e) runs the project without it, and the rig notes that; such a release refuses M's plan too, so its reviewers never come to GitHub ([`lib/tmux-proof.sh`](./lib/tmux-proof.md#libtmux-proofsh)'s `write_legion_config`).

- P, the parent, whose own plan is `own` (`implementer`), `own-test` (`tester`, needs and attests `own`) and `own-accept` (`acceptance`, `agent="owner"`, needs `own-test`), and its two children, C1 and C2, each an issue of the same three tasks under the names `child`, `child-test` and `child-accept`, which the person files under P in `backlog`.
  Each of those issues has a tester because a merge needs a test or review that attests each task it holds.
  P's spec tells its architect to give both children their plans, to start C1 when it begins, and to leave C2's status to the person, who moves it to `todo` and labels it `legion`, in that order, once the checks of P's own task and of M have been judged, whatever they came to, so that where P's own task merged, P has no open task of its own while a child is open.

The daemon keeps no plan record of a task-form plan, so every check reads M's and P's plans from Dispatch: its steps read (`dispatch_steps`, `GET /api/v2/issues/{key}/step-tasks`) gives each task with its `document` and `needs`, its workflow read (`GET /api/v2/issues/{key}/workflow`) names the tasks of the plan in force (a historical task can hold a document too), and a merge run's task is `generated/merger/<generation>/<block_id>`, which the checks map to the plan task it merges through the plan document's blocks (`GET /api/v1/artifacts/{id}/versions/{v}?blocks=true&task-identities=true`).
A release before #13801 serves no workflow read: where that read answers 404 for an issue that Dispatch's issue read finds, the checks take no plan of the issue to be in force unless the steps read gives a task a document.

## The checks

Each check prints `== <check>`, its notes indented, and one of:

- `ok <check>`;

- `FAIL <check>: <why>`;

- `UNKNOWN <check>: it needs <check>, which did not pass`, where a check the check needs did not pass, so nothing was judged.

A failed scenario check does not end the run: M and P are judged apart, and the person moves C2 to `todo` and labels it `legion` whatever the checks before it came to.
The last line is `multi-task release e2e: PASS`, or `multi-task release e2e: FAIL (<check>:<outcome> …)` naming every check that did not pass, and the run exits 0 only on PASS.
A failure in `prerequisites`, `rig`, `issues` or `start-second-child` ends the run at once, and so does a guard that ends the run's panes: the watcher's, for a pane whose endpoints leave the rig, and the airlock guard's (below).

| check | needs | what it holds | where it reads |
| :--- | :--- | :--- | :--- |
| `p-child-started-by-architect` | | P's architect wrote C1's `todo` in Dispatch itself: the status change that moved C1 out of `backlog` is to `todo` and names a session of P's architect, never the daemon's `legion-daemon:<project>`; C2 stays in `backlog`. The check judges who wrote the status alone: C1 also needs its own `legion` label to start, and `c1-done` shows that it started | C1's event log; P's architect's sessions, from the claim events of P's log (a relaunch claims again) and the claims list |
| `m-plan-taken` | | Dispatch's steps of M hold M's nine tasks as the plan in force, with exactly the needs the spec gives each (`early` none, `early-test` `early`, `early-accept` `early-test`, `left` and `right` `early`, `checks` `left` and `right`, `checks-test` and `checks-review` `checks`, `checks-accept` `checks-test` and `checks-review`); a refused plan fails it, quoting the architect's `Plan refused:` comment and the answer `register_plan` gave where it was called | Dispatch's steps of M (the tasks the workflow read's plan names); Dispatch's workflow read of M; M's event log (the architect's `comment.created`); the `PLAN_REFUSED` text of a tool result in the architect's transcript, the one record of `register_plan`'s 409 |
| `p-own-task-ends` | | P's own task merges while C2 stands in `backlog`; the start of that merge run opens the window `p-quiet-while-child-open` judges | Dispatch's steps of P (its merge run); C2's status |
| `m-tasks-at-once` | `m-plan-taken` | `left`'s and `right`'s implementers worked at one time: the later start before the earlier end, where a start is the later of the step's `started_at`, which for a plan in task form is the time Dispatch granted the task, and the start of its worker's Oh My Pi session, which the header of the session file gives (`worker_began`); a step whose session has no file is `UNKNOWN` | Dispatch's steps of M; the panes' session files |
| `m-early-merges-first` | `m-plan-taken` | `early`'s pull request in the run's repository merged into `main` before the first step of `left` or `right` started: that start is at least one second, the precision of GitHub's `merged_at`, after the merge, or after the end of `early`'s passed merger run of the same pull request in the same repository, which Dispatch takes only once it has recorded the merge; the merger's report may come after the start, so the check reads GitHub first and the merger run only inside the merge's second, where without such a run it fails as UNKNOWN | Dispatch's steps of M (early's pull request in the run's repository; the first start of left and right; early's merge run and its end, mapped through M's plan blocks); GitHub's pull request |
| `m-joined-test-and-review` | `m-plan-taken` | `checks-test`'s tester and `checks-review`'s reviewer worked at one time, each start read as in `m-tasks-at-once`, on one head, and that head holds `early`'s merge commit and the final commits of `left`, `right` and the joiner `checks` | Dispatch's steps of M (with early's pull request number); the panes' session files; GitHub's pull request and its compare of each commit to the head |
| `m-owner-accepts` | `m-joined-test-and-review` | once `checks-accept` has passed, the acceptance steps of `early-accept` and `checks-accept` passed in a session of M's architect | Dispatch's steps of M; M's architect's sessions |
| `m-two-merges` | `m-plan-taken` | two pull requests of M merged into `main`, one of `early` and one of `checks` | Dispatch's steps of M (merge runs, mapped through M's plan blocks, and each task's pull request number); GitHub's pull requests |
| `m-done` | `m-two-merges` | M stands `done`, and its last status change is the daemon's | M's issue and event log |
| `c1-done` | | C1 stands `done`, with a merge run that passed | C1's issue and steps |
| `p-quiet-while-child-open` | `p-own-task-ends` | since P's merge run started, while C2 stands open and P has no open task, the daemon wrote no status of P, and Dispatch holds P open on C2 | P's event log, by time; Dispatch's close read of P (`GET /api/v2/issues/{key}/close`), whose `CLOSE_CHILD_OPEN` blocker names C2 |
| `c2-done` | | C2, which the person started, stands `done` | C2's issue |
| `p-done-once` | `c1-done`, `c2-done` | the daemon wrote P `done` once, after both children closed, and since P's merge run started wrote no status of P but that `done` and any `testing`, which must follow the last child's close | the event logs of P, C1 and C2; Dispatch's steps of P (its merge run's start) |
| `p-tree-closes-at-once` | `p-done-once` | P's tree stopped at P's done: it runs no more (`treeRuns` false) and P is out of `admission.trees`; P's `lingerUntil` is the rig's `linger_hours` (72, which the rig writes in `legion.yaml`) from the last `done` of P that the daemon wrote, up to 300 s later, as the daemon starts the linger when it reads that `done` back; and C1 and C2 still stand in P's tree | the daemon's state; P's event log |
| `every-launch-endpoint-checked` | | the daemon launched a pane, and every pane it launched was endpoint-checked before it registered | the watcher's record against the daemon's launches |

The gates each check waits on, where a release lacks them:

- `m-plan-taken`: a release that reads only positional plans refuses M's task-form plan, and so does a release that refuses a second separately merging task; every check of M after it is then `UNKNOWN`.

- `p-child-started-by-architect`: a release in which the daemon writes a child's `todo`, as `release_children` did before it answered `410 ROUTE_REMOVED`, fails it, naming the daemon's write.

- `p-own-task-ends`: a release that gives a parent's admission slot back to wait on its children never merges P's own task before C2 starts, and fails it; `p-quiet-while-child-open` is then not judged.

- `p-quiet-while-child-open`: a release that writes a parent's status from its own merge while a child is open fails it, where `p-own-task-ends` passed.

- `p-done-once`: a release that writes P `done` more than once, or before its last child closed, fails it.

- `p-tree-closes-at-once`: a release whose closed root's tree still runs, or whose root lingers for another time than `linger_hours` from its `done` or not at all, fails it, naming `treeRuns`, `admission.trees` or `lingerUntil`.
  `scripts/e2e/lib/tmux-proof-tree-close.test.ts` holds the judge's cases: the state of a recorded run, and a control for each of those faults.

A run at a release that lacks a gate is the control of each check that gate decides and that the run judges: the check fails there for the reason it exists.
A check that a release's earlier failure leaves unjudged has no control in that run.

## The daemon's GitHub grant

On the proxy route every GitHub call of the daemon's and its panes' goes through the airlock proxy of the daemon's own `agent-secrets` run, and works only while that run's grant lasts; past its end the airlock refuses each call, and the broker counts every refusal against the operator's session.
The run reads the grant's end from the broker as soon as the daemon serves ([`lib/airlock.sh`](./lib/airlock.md#libairlocksh)'s `airlock_grant_end`), and notes it.
Its airlock guard then ends the daemon and its tmux server five minutes before that end, or at the first airlock refusal in the daemon's log ([`airlock_guard`](./lib/airlock.md#libairlocksh) names the forms a refusal takes), whichever comes first, and the run's next wait ends the run, naming why; a refusal that only a pane meets is not in that log.
The leases the daemon takes from its token command end before the nested grant each names does ([`lib/github-apps.sh`](./lib/github-apps.md#libgithub-appssh)), so a run that ends well before its grant makes no refused call.

## Evidence and teardown

The evidence directory holds `transcript.log`, the run's own output; `release.txt`; `issues.txt`, the run's four keys; `outcomes.txt`, each check and what it came to; `checks/<check>/`, every read a check judged, as it read it; `relay.jsonl`, the stand-in's deliveries; `logs/`, the daemon's, Dispatch's, Dispatch's GitHub adapter's, the listener's, the relay's, Postgres's, NATS's and the builds'; `model-gateway/`, each model call's record; and `transcripts/`, every Oh My Pi session of the run's profile.
The `EXIT` trap stops every process, sweeps the run's marked processes, copies the transcripts, closes the run's open pull requests on the smoke repository and deletes every branch of the run's project there.
A merged pull request stays merged: its files are under `multi-task/<key>/` on the smoke repository's `main`, which no later run reads.
