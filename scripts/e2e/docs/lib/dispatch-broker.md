# lib/dispatch-broker.sh

The local secrets broker for harnesses that run their own Dispatch, sourced after `lib/rig.sh`.
A daemon that configures `dispatch_url` refuses to boot without `dispatch_token_broker` (`packages/daemon/internal/daemon/bootreads.go`, `sharedBearerRefusal`), so it trades its machine identity at a broker for a token of `legion-daemon:<project>`, and Dispatch reads that token back at the same broker.
The broker is this checkout's `packages/envoy/cmd/cipher-fake`, which mints the daemon's token (the one project, scope `legion-status`) and answers Dispatch's introspection of it.
It checks no subject token and takes any bearer, so the identity file the daemon presents is a placeholder.

`dispatch_broker_start` needs `go`, with which it builds the broker into `$work/bin`.
Where the caller sets `dispatch_broker_program`, it runs that program on `$bun_bin` in place of building the broker: under Bazel, [`verification-results.sh`](../verification-results.md#verification-resultssh) sets it to its bundle's `fake-broker.js`.
It starts the broker as the service `dispatch_broker` on a port the kernel chose and sets:

- `dispatch_broker_url`: the broker's URL.

- `dispatch_broker_dispatch_env`: `DISPATCH_AGENT_SECRETS_URL` and `DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE`, for Dispatch.

- `dispatch_broker_daemon_env`: `AGENT_SECRETS_URL`, `AGENT_SECRETS_MACHINE_IDENTITY=kubernetes` and `AGENT_SECRETS_MACHINE_TOKEN_FILE`, for the daemon process or the driver that seeds daemon records.
  Pass them with `env` right before the driver or `legion start`, inside any `agent-secrets run` that wraps the daemon.

When it is sourced it records the caller's own `AGENT_SECRETS_URL`, `AGENT_SECRETS_MACHINE_IDENTITY` and `AGENT_SECRETS_MACHINE_TOKEN_FILE` in `dispatch_broker_client_preamble`: shell text that gives each name its value back, or unsets it.
A command the daemon runs that calls the real broker runs it first ([`lib/github-apps.sh`](./github-apps.md#libgithub-appssh)'s `github_apps_client_preamble`).

The daemon's `legion.yaml` sets `dispatch_token_broker: true`.
Under tmux it keeps `dispatch_token_file`, which is then the bearer of each Claude Code pane; each Oh My Pi pane trades a session of its own.
[`claude-backend-tmux.sh`](../claude-backend-tmux.md#claude-backend-tmuxsh), [`lib/tmux-proof.sh`](./tmux-proof.md#libtmux-proofsh), [`single-node-acceptance.sh`](../single-node-acceptance.md#single-node-acceptancesh), [`check-states-publish.sh`](../check-states-publish.md#check-states-publishsh), [`results-many-heads.sh`](../results-many-heads.md#results-many-headssh), [`verification-results.sh`](../verification-results.md#verification-resultssh) and [`dispatch-record-events/run.sh`](../dispatch-record-events.md#dispatch-record-eventsrunsh) source it source it.
