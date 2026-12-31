# lib/tmux-deployment.sh

The scratch Legion deployment a stage proof on tmux runs its daemon in, which [`claude-backend-tmux.sh`](../claude-backend-tmux.md#claude-backend-tmuxsh) and [`multi-task-release.sh`](../multi-task-release.md#multi-task-releasesh) share.

```sh
. "$(dirname "$0")/lib/tmux-deployment.sh"     # sourced, never run, first thing
drop_role_environment
```

Its other functions call [`lib/rig.sh`](./rig.md#librigsh), `lib/dispatch-identity.sh`, [`lib/dispatch-broker.sh`](./dispatch-broker.md#libdispatch-brokersh), [`lib/workflow.sh`](./workflow.md#libworkflowsh) and `lib/nats-server.sh`, which the proof sources before it calls them.
A proof keeps its own `legion.yaml` (`write_legion_config`) and its own `agent_descendant`, the pane's agent the watcher reads, where its agents differ: the Claude Code proof puts its implementer on Claude Code, while [`multi-task-release.sh`](../multi-task-release.md#multi-task-releasesh), whose every agent is an Oh My Pi pane, uses those of [`lib/tmux-proof.sh`](./tmux-proof.md#libtmux-proofsh).

Each item below names a function, then what it does.

- `drop_role_environment`

  takes the caller's own Oh My Pi session and profile (`PI_*`, `OMP_*`, `OMPCODE`) and its NATS variables (`NATS_*`) out of the shell in every run, since a pane would take that session's file, overlays and id for its own, and one that inherited an operator's `NATS_AUTH=broker` exits at its claim's boot; and, when `LEGION_ROLE` says the script runs inside a role's process, as in an issue pod, the role's production Envoy and Dispatch, its GitHub routing and its Legion role too, all but the run's own `LEGION_E2E_*` inputs and `LEGION_OMP_PATH`.
  An operator's own Envoy and Dispatch variables stay, since on the proxy route the daemon's token command trades in that session at the secrets broker;
  `role_environment_dropped` holds the names it dropped, never their values

- `require_postgres`, `start_postgres`, `start_nats`, `stop_rig_services`

  the rig's Postgres and NATS: a private cluster of the checkout's `packages/daemon/docker/legion-testpg`, for the user named after `deployment_tag`, on a socket under `work` alone, and the nats-server `packages/envoy/go.mod` pins, built for the run and started with `-p -1`, so the kernel chooses its port, which the run reads from the server's log;
  neither server is a container: a test must not publish a host port that Docker chooses;
  `require_postgres` refuses, by name, a `work` that is no absolute path of letters, digits, `/`, `.`, `_` and `-` alone, since the socket's directory is part of each PostgreSQL URL, and a machine where `legion-testpg check` finds no server, no `en_US.UTF-8` locale, no pgvector or no pg_textsearch;
  [`lib/workflow.sh`](./workflow.md#libworkflowsh)'s `db_value` reads the daemon's database there with `psql`

- `resolve_omp`

  readies the Oh My Pi every pane runs: `LEGION_OMP_PATH` where it is set, and otherwise the build `pin` names, which mise installs when it has none

- `route_proof_human_gh`

  makes the driver's own `gh` the proof human through the broker proxy profile `LEGION_E2E_PROOF_HUMAN_SECRET` names, where the caller's `gh` is not the proof human, as in an issue pod;
  each broker grant names `deployment_label` in its reason

- `read_role_apps`, `write_role_apps`, `note_github_route`

  choose the GitHub route, the key route where `LEGION_E2E_REVIEW_APP_KEY_COMMAND` is given and the proxy route otherwise, read and write that route's `github_apps` block ([`lib/github-apps.sh`](./github-apps.md#libgithub-appssh)), and note each role's App and the proof human's credential in one line

- `make_state_dir`

  makes the daemon's state directory `$state`, mode 0700, whose `secrets` is a link to a private directory of the run in `/dev/shm`:
  the daemon writes there each pane's GitHub credential, a clone's token and, on the proxy route, the address of the broker's proxy with its password, and a failed run keeps `$state` but never `/dev/shm`;
  the daemon of an older release tree, which `workflow-production.sh` and `multi-task-release.sh` can run, keeps a clone's token directly in `$state` while it clones

- `start_listener`, `start_dispatch [VAR=VALUE…]`

  the Envoy listener, whose machine id is `deployment_tag` and the shell's pid, and the scratch Dispatch, each on a port the kernel chose and held until it serves, on `rig_path`, so neither finds the proof human's `gh`;
  each `VAR=VALUE` is a setting of the run's own added to Dispatch's environment, as the multi-task proof lists its project in `DISPATCH_PARENT_STATUS_RULE_PROJECTS`

- `start_daemon [VAR=VALUE…]`, `airlock_grant_end`

  the Go daemon built at `$work/legion`, under the proof's `legion.yaml`, on a port held until it serves, each `VAR=VALUE` a setting of the proof's own added to its environment, as the Claude Code proof adds its Claude Code launch;
  on the proxy route it runs inside one `agent-secrets GITHUB_WRITE --target <repo>` run, whose proxy every GitHub call of the daemon's and its panes' goes through, and that run writes its grant to `$work/airlock-grant`, from the directory agent-secrets names the run's certificate bundle for (`<grant id>.<hash>`);
  the broker hands a run the session's live grant of the same profile, target and lifetime, with that grant's own end, so the run asks one of eight lifetimes from 21592 to 21599 seconds by the hour it starts in (hours since the epoch, modulo 8), and the grant it holds was made that hour, with at least 4 h 59 min left;
  `airlock_grant_end` prints that grant's end from the session's live grants (`agent-secrets self --json`), or fails naming why, and the multi-task proof's airlock guard ends its daemon and panes before it

- `claim_session_file`, `claim_session_text`, `workspace_jj`

  the runtime seam [`lib/workflow.sh`](./workflow.md#libworkflowsh) reads a pane through on this host: a claim's session file from the operator's claims listing, and `jj` in an issue's workspace

- `read_environ`, `pane_shim`, `claim_incarnation`, `endpoint_mismatch`, `pane_agent_read`, `assert_claim_endpoints`, `pane_watcher`, `unchecked_launches`, `no_unchecked_launches`, `report_unchecked_launches`

  the production guards: the watcher reads every pane the daemon launches as soon as its agent process exists, through the proof's `agent_descendant`, and kills the run's tmux server where the agent's environment names a Dispatch, a listener or a NATS outside the rig, or carries a model credential;
  the guard reads the pane's Dispatch credential in the order Dispatch's client chooses it: with `DISPATCH_TOKEN_BROKER=1`, an Oh My Pi pane under `dispatch_token_broker` trades a session of its own, so `AGENT_SECRETS_URL` must name the run's own secrets broker ([`lib/dispatch-broker.sh`](../../lib/dispatch-broker.sh)) and `AGENT_SECRETS_MACHINE_IDENTITY` must be `pane`; with `DISPATCH_TOKEN_BROKER` unset, the pane reads the daemon's copy of the shared bearer, `DISPATCH_TOKEN_FILE` under the run's `state/secrets`, and its machine identity is not `token-file`; any other `DISPATCH_TOKEN_BROKER`, a `DISPATCH_TOKEN_FILE` elsewhere, or a `DISPATCH_TOKEN`, `DISPATCH_TOKEN_BROKER_READ`, `DISPATCH_BROKER_TOKEN_FILE` or `DISPATCH_BROKER_DPOP_KEY_FILE`, each of which the client would use in place of the rig's credential, is a mismatch;
  `assert_claim_endpoints` makes the same check of one role's pane before a proof instructs it, and `no_unchecked_launches` holds every launch the daemon logged to the watcher's record
