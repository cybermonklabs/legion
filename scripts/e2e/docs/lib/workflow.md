# lib/workflow.sh

The vocabulary of a stage proof that drives Dispatch issues through the Go daemon's workflow with real agents:
Dispatch, the daemon's state, each phase's worker, the smoke repository's pull request under the proof human, and the handoffs the daemon accepted.
The Claude Code backend proof sources it after [`lib/rig.sh`](./rig.md#librigsh).

```sh
. "$root/scripts/e2e/lib/workflow.sh"     # sourced, never run
```

The caller sets `work` (holding `legion`, `legion.yaml`, `operator-token`, `dispatch-auth-header` and `dispatch-human-header`, the last two written by the caller), `project`, `repo`, `dispatch_base`, `dispatch_actor` (the session every proof-human write names as its actor, or empty), and `pg_url` (the daemon's Postgres, which [`lib/tmux-deployment.sh`](./tmux-deployment.md#libtmux-deploymentsh)'s `start_postgres` or `single-node-acceptance.sh`'s own `start_postgres` starts), and sources [`lib/rig-services.sh`](./rig-services.md#librig-servicessh), through whose `pg_dsn` `db_value` reads that Postgres with `psql`.
It defines `note` and `fail`, and the runtime seam, the only reads that depend on where an agent runs:

| seam | the caller's definition |
| :--- | :--- |
| `assert_claim_endpoints ISSUE ROLE` | fails the check when the claim's process could reach a service outside the rig; every instruction runs it first |
| `claim_session_text ISSUE ROLE` | prints the claim's session file, and fails when there is none |
| `workspace_jj ISSUE ARGS…` | runs `jj ARGS…` in the issue's workspace |

`new_issue TITLE [PARENT] [SPEC]` creates each issue a proof drives.
A root carries the Dispatch label `legion`, which hands it to the Go daemon (the daemon admits no root without it), and `SPEC` as its primary document, `smoke_spec` when `SPEC` is omitted.
A child carries neither.
The daemon admits a child only with its own `legion` label, so a proof whose child must start adds the label to it first.

`dispatch_human METHOD PATH [BODY]` is every proof-human write, over `dispatch-human-header`.

`dispatch_get_v2 PATH` reads `/api/v2/PATH` with `dispatch-auth-header`, as `dispatch_get` reads `/api/v1`.
`issue_close_read ISSUE` prints Dispatch's close read of the issue (`GET /api/v2/issues/{key}/close`): its `state` and the `blockers` that refuse its verified close now, each `{rule, keys, count}`.
The daemon serves no close wait, so a proof reads why an issue stays open from this read.

`dispatch_steps ISSUE` prints `{issue, tasks}`: the issue's key and the items of Dispatch's `GET /api/v2/issues/<key>/step-tasks`.
It fails for an issue of more than 200 tasks, which one page does not hold.

`claims_list` reads `legion claims list --json` with the daemon's configuration and the operator bearer from `$work/operator-token`.

`gh_bounded ARG…` runs the driver's `gh` with `ARG…` under a bound of `gh_seconds` (120 s), with its stderr in `$work/gh-bounded.err`, and `gh_said STATUS` prints what that call did: "gh gave no answer within 120s" for `timeout`'s 124, or `gh`'s exit status and stderr.
A `gh` that mints a token on each call can take more than a minute on a busy machine, so each `gh` call of the libraries may take `gh_seconds`.
A caller keeps `gh_bounded` alone in its command substitution, with any request body in a file and any parse after it returns, so the status `gh_said` reads is `gh`'s own.
The prerequisites' read of the run's repository uses the pair, and so does `close_run_pull_requests`, which closes the run's open pull requests at teardown and prints each list, close or state read that fails with what `gh` said.

`require_proof_human` is the proof human's precondition, which every stage proof that writes to GitHub as the proof human runs in `prerequisites` before its first `gh` call.
It asks the driver's `gh` which account it acts as, through GraphQL's `viewer` with `GH_REPO` naming `repo` (the owner the dotfiles shim routes by):
an App installation token answers `viewer` with the App's bot login, where REST's `GET /user` refuses one (403, "Resource not accessible by integration").
Unless the answer is the proof App's bot login, which the library holds fixed in `proof_human_login` (a proof App of another login, or one GitHub renamed, needs that line changed), it fails the check in one line:
the account it found ("no account" when `gh` gave none, and why when it gave no answer within `gh_seconds`), the requirement (the operator's own Oh My Pi session, not a Legion pane, or a Legion issue pod with `LEGION_E2E_PROOF_HUMAN_SECRET` naming the proof human's broker proxy profile, with no personal `GH_TOKEN` in its environment), and whatever `gh` wrote to stderr, where the shim names an inherited `GH_TOKEN`.

`read_app_logins` proves the run's two role Apps against GitHub and reads the bot login of each, as GitHub names it today, and every check that names an App compares with it:
no script carries an App's name or id, so an App renamed on GitHub changes what the run reads and no line of it, and a name another App takes over later is never mistaken for Legion's.
It runs [`check_github_apps`](./github-apps.md#libgithub-appssh) over the run's `$work/github-apps.yaml`, whose `lib/app-logins.ts` runs each App's one credential command as the daemon runs that one (`sh -c`, stdin closed, the NATS seed variables dropped; for the implement App's `github_apps.implement.token_command` the owner, repositories and read-only flag set empty, and for the review App's `github_apps.review.private_key_command` none of those three touched, since the daemon sets none of them for a key command), reads the bot login from GraphQL's viewer under an installation token of the App — the first of the release the token command printed, or the one the key mints below — and reads the App's id and permissions from `GET /apps/<slug>` under the same token, so the login is `<slug>[bot]`, the one the daemon reads at boot for the identity each role commits, pushes and reviews as.
The review App's key stays in that process: it signs an RS256 App JWT there, `GET /app/installations` names an installation of the App under that JWT, and `POST /app/installations/<id>/access_tokens` mints the token the two observations above are made with, so the key path proves at least what the token path proves.
The two Apps resolving to one login fail it, as the daemon refuses at boot, unless the block sets `one_app_for_both_roles: true`, under which both roles' login is the one App's; so does a read of either App whose credential command fails, whose release holds no live installation token, whose key signs no App JWT GitHub mints a token for, whose viewer is no App's bot, or whose answer names another App id or lacks the write permission the role's work needs, the run failing with the reason the helper names by the App's role and id:
a GitHub that never answered, an answer that is not 2xx (GitHub's 401 for a token it does not take), an answer naming another id (both ids named, never a token), or one without the role's permission (which refuses the two Apps configured the other way round).
A stage proof calls it once in `prerequisites`, after `require_app_inputs` and `write_github_apps` and before its first write anywhere and any check that needs a login.
`role_app ROLE` then prints the login of the App it gives a role by its name alone (the implement App's for the implementer and the merger, the review App's for every other name, the controller's included), as REST and git name it;
it fails, saying so, when `read_app_logins` has not run.
A role of an issue's plan, which acts as the App of its type, is a name it does not read.

Every wait for an issue to reach one phase is `wait_for_phase ISSUE PHASE [SECONDS]`:
`phase_seconds` (600 s, the proof's budget for an agent's turn), unless the phase's worker runs a whole loop and the caller passes its own bound:
planning, whose planner runs its gap analyst and its plan-review rounds, which have no limit, before its handoff.
`wait_for_architect ISSUE` and so `architect_takes_catch_up ISSUE LABEL`, which then waits for that architect's `catch-up` notice, require that architect to be live.

The handoff checks read the daemon's phase record (the `phases` table joined to `issues`, and the same row as `legion state --json` shows it under `.workers[ROLE]`), not the ids of the facts it processed, so they hold whatever format a handoff event id takes.
A role's completion of a file-backed phase (planning, implementing, testing, reviewing) carries its handoff report, which the daemon writes as the Dispatch handoff record as itself (`legion-daemon:<project>`, on its broker token), naming the session the role's claim registered as the record's `step_session` (`handoffRecord`:
its id and version), and the head that report names under `head` (`handoff_commit`:
the head the work it reports was done against, which for the implementer in implementing the `legion` tool holds to be the commit the workspace stands on, pushed to `legion/<issue>@origin`).
The merger's report names the pull request head GitHub merged, not the workspace head.
The daemon empties both when a transition starts that role on a new phase (`clearHandoff`, `packages/daemon/internal/workflow/effects_handoffs.go`).
A round is the count of the move back `reviewing-implementing` (`review_round`): on the implementer's phases row for an issue with no plan rows, and on its task (`plan_tasks.backward_moves`) for one with plan rows.
Read right after the transition a completion caused, a role's handoff is that phase's own:
`assert_round_handoff ISSUE ROUND` (testing reached on the implementer's completion of that round;
in the default steps, implementing moves to testing only on it), `assert_handoff_record ISSUE ROLE PHASE ROUND` (Dispatch's `GET /api/v2/handoffs/<id>` holds the record as the issue's handoff of the role's word
— `plan`, `implement`, `test`, `review` — at the version named, written by the session `legion-daemon:$project`, the daemon of the run's project, with `step_session` the session the role's claim registered;
for the implementer, its commit is authored and committed by its own App, read with `workspace_jj`).
