# nats-callout-sessions.sh

Run `bazel test //scripts:nats_callout_sessions_test` for the plugin proof.
It uses the real NATS callout stack and client code with stand-in hosts.
Bazel supplies the server and client programs, the Bun install and PostgreSQL.
The optional `--real-hosts` run below needs live model credentials.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/nats-callout-sessions.sh [--packed] [--wss] [--binaries <dir>]     # → "nats-callout-sessions: 24 of 24 checks passed (hosts: plugins)", exit 0
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/nats-callout-sessions.sh --real-hosts
```

The live proof of the NATS auth service's `r-kinds` and `r-refusal` with sessions: its verification's check `c-callout-kinds-plugins` in the default mode, and `c-callout-kinds` with `--real-hosts`.
An Oh My Pi session, a Claude Code session and two Codex CLI sessions, each connecting to the hub with its own broker token, are admitted to their own subjects, receive a direct message and handle it, again after a restart of the listener, again after a restart of the hub's server on the same store, and one sent while the session had no connection;
and a probe run in one session's own environment is refused another session's subject by name.

The stack is `packages/envoy/scripts/dev-stack.sh --callout`: the brokers, the listener, the read service, fan-out, the role service, and `nats-server` behind the NATS auth service, each the process production runs, built from this checkout.
The Bazel test passes `--without-dispatch` because the sessions register with the broker, the listener takes each send, and the read service gives each session its mail.
The fixture completes the empty private-project list before the listener starts, so the listener can use it through both hub restarts.
Manual commands above start Dispatch as part of the full dev stack.
dev-stack.sh restarts natsd (SIGUSR1) and the listener (SIGUSR2) in place, on the address and port each served, and natsd on the same JetStream store and callout keys.
It runs its sessions two ways.

By default each plugin runs its own code under a stand-in host, in its own process and without a model:
the Oh My Pi extension under the stand-in host its own suite drives (`packages/pi-envoy/scripts/role-takeover/omp-client.ts`),
Claude Code's channel server under a stand-in `claude` that speaks MCP to it and plays the Legion inbox it writes each delivery to (`role-takeover/claude-client.ts --inbox`),
and the Codex plugin, `@sjawhar/codex-envoy`, built and packed as the release packs it (`scripts/build.ts --codex-out`, `bun pm pack`) and installed where Codex installs it, under a stand-in `codex` (`role-takeover/codex-client.ts`, compiled into a binary named `codex`).
The stand-in starts the plugin's MCP server from the installed manifest with only the manifest's `env_vars`, the variables Codex CLI 0.154.0 hands every MCP server and, where a run sets it, `NODE_EXTRA_CA_CERTS`, runs the plugin's hooks as Codex does (`SessionStart` at the first prompt and at `/new`), keeps the transcript the plugin reads, and answers the plugin's `codex queue`.

`--packed`, for a change of the plugins' connections, runs the same stand-ins on every plugin as its release holds it:
pi-envoy's `dist/envoy.js` out of the tarball `lib/pack-plugin.sh` packs, claude-envoy's `dist/envoy-channel.js` out of `scripts/build.ts`, and codex-envoy as in the default.
Each session token then lives 60 s, so a renewal falls inside the run, and it adds the `token-renewed` and `receives-after-renewal` checks (`32 of 32 checks passed (hosts: plugins)`).

The hub also takes WebSocket clients over TLS, by a certificate that natsd makes for its own address, and the sessions that dial it there trust that certificate by `NODE_EXTRA_CA_CERTS`.
In the default mode the Claude Code session dials that address and the others dial TCP.
`--wss`, with or without `--packed`, has every session dial it, and the `dials-wss` check then runs for each (`27 of 27`, with `--packed` `35 of 35`).
Codex CLI does not hand that variable on, only its stand-in here does; a hub behind a public certificate needs no such variable.
The probes dial TCP in every mode, and so do the sessions of `--real-hosts`.

`--real-hosts`, run by hand on a Legion pod or any box given the pins and the model routes, is the hosts themselves:
the Oh My Pi binary in RPC mode with this checkout's pi-envoy packed as the release packs it, the pinned Claude Code under `legion claude-bridge` (built from this checkout) with this checkout's claude-envoy,
and the pinned Codex CLI in a tmux server of the run's own with this checkout's codex-envoy packed as the release packs it and installed with Codex's own `codex plugin marketplace add` and `codex plugin add` into a fresh Codex home under `${XDG_CACHE_HOME:-$HOME/.cache}` (outside `TMPDIR`, where Codex refuses its helper binaries).
It needs a model route (`LEGION_E2E_MODEL_BASE_URL`, `LEGION_E2E_MODEL_KEY_FILE`, `LEGION_E2E_MODEL_ID`, `LEGION_E2E_CLAUDE_MODEL`), the omp binary (`LEGION_E2E_OMP_PATH`, default the build `.omp-pin` names where mise has it installed, else the `omp` on `PATH`, else the worker image's `/opt/omp/bin/omp`), its `--version` held to `.omp-pin`'s release and a mise install of oh-my-pi to its build, and the Claude Code pin (`LEGION_E2E_CLAUDE_CODE_PIN`, default the worker image's `/opt/legion/claude-code`), installed under `$TMPDIR` with `npm ci` and its `--version` held to the pin.
Codex needs a route of its own, an OpenAI Responses-compatible endpoint, and its pin: `LEGION_E2E_CODEX_BASE_URL` (the endpoint, its `/v1` included), `LEGION_E2E_CODEX_KEY_FILE` (its key, preflighted: `GET /models` must answer the key 200 and list the model, and answer no key otherwise), `LEGION_E2E_CODEX_MODEL`, `LEGION_E2E_CODEX_PATH` (the `codex` binary) and `LEGION_E2E_CODEX_VERSION` (the release the deployment pins, tested with 0.154.0), which `codex --version` must print as `codex-cli <version>`.
A missing input refuses the run, naming it; it needs `tmux` too.
It runs every check but `sent-while-away`, which freezes the stand-ins, and `receives-after-switch`, which drives each host's switch through its stand-in, and `dials-wss`, and adds `transcript-in-evidence` for each Codex session (`17 of 17 checks passed (hosts: real)`).

In both, the Oh My Pi session is told `NATS_AUTH=broker` in its environment and the Claude Code session `"natsAuth": "broker"` in its `envoy.json`, so both ways of naming the credential run.
A Codex session can be told either way, so there are two: `codex-env`, told `NATS_AUTH=broker` in its environment alone, which reaches the plugin's MCP server only because the plugin's manifest names `NATS_AUTH` among its `env_vars`, and `codex-file`, told `"natsAuth": "broker"` in its `envoy.json`.
Each trades the stack's pod identity for a token naming its own session, which the script first registers for that pod, as a deployment's daemon does.
The broker's answer to that trade puts the session on the native path, and each `envoy.json` names the hub among its `nativeNatsUrls`.

| check | what it holds |
| :--- | :--- |
| `receives (omp)`, `receives (claude)`, `receives (codex-env)`, `receives (codex-file)` | a direct message (`POST /v1/messages/send`) reaches the session, and the session handles it: in the read service's report (`envoy-admin session report`, signed in as the stack's operator) the place of the session's mailbox moves past where it stood before the send, and up to the newest copy; the hub lists the connection as admitted as `session/<id>` (`/connz?auth=true`), and the host shows the message |
| `receives-after-listener-restart (…)` | the same, after the listener was restarted on its port |
| `receives-after-hub-restart (…)` | the same, after natsd was restarted on its address and port and store, while the plugins ran, and the listener reconnected to it: it is the run's first outage, so a plugin redials at once, while the hub is down, unless its token was renewed just before, when it waits first |
| `sent-while-away (…)` | the run stops every plugin's process, restarts natsd once more, sends each session a message while the hub lists no connection admitted as it, and lets the processes go on: the session handles the message and the host shows it once; a list that cannot be read fails the row |
| `token-renewed (…)` | `--packed` only: with nothing restarted, the hub lists a connection of the session that it did not list at the start, and the hub still lists the session as admitted 2 s after the token of the first connection ended, which only a renewed token allows; it fails where the hub listed none to begin with |
| `receives-after-renewal (…)` | `--packed` only: the same as `receives`, on that connection |
| `receives-after-switch (…)` | the same for the session ids each host switched to: Oh My Pi's `/new` (`omp-client.ts` `switch`), Claude Code's `/clear` (`claude-client.ts` `clear`, the handoff file the channel server adopts) and Codex's `/new` (`codex-client.ts` `new`, whose `SessionStart` hook writes that handoff file), each plugin moving its connection to the new id's token before it asks for that id's mail |
| `dials-wss (…)` | the default mode and `--wss`: after each receive of the run and after `sent-while-away`, the hub lists every connection admitted as the session as a WebSocket with a TLS version (`/connz`) |
| `probe-refused-other-session` | `natsprobe` in the Oh My Pi session's environment is served the subject of its own live view and refused the Claude Code session's: `Permissions Violation for Subscription to "agentstream.<id>.control"` |
| `probe-refused-other-session (codex-env)`, `(codex-file)` | `natsprobe` in the environment the Codex session's plugin server got (read from its `/proc/<pid>/environ`, so as the manifest's `env_vars` filtered it, and only where the plugin's own settings receive messages there, as [`codex-probe.ts`](../../../packages/pi-envoy/scripts/role-takeover/codex-probe.ts) reads them) is served its own subject and refused the Oh My Pi session's, and in the Oh My Pi session's environment it is refused the Codex session's |
| `transcript-in-evidence (codex-env)`, `(codex-file)` | `--real-hosts` only, read after the teardown: the `sessions/` the teardown left in the evidence holds the Codex session's own transcript, the file its receives read, whose first line names the session's id; the row copies nothing itself |

Before sending, `receives` and `receives-after-switch` wait for both hub admission and live registration with the listener.
A receive that fails says where it stopped: `not admitted` when the hub lists no connection admitted as that session; `not handled` when the host shows the message but the session's place did not move.
Five negative controls, `NATS_CALLOUT_SESSIONS_CONTROL`:
`seedless` starts every session with no credential named, so the auth service admits no connection and every receive FAILs `not admitted`, and every `sent-while-away` and the Claude Code `dials-wss` FAIL too; every probe row, which trades with the broker variables alone, passes;
`untrusted-hub` (default mode) leaves the hub's certificate out of the environment of each session that dials `wss://`, so its plugin admits no connection: its receives FAIL `not admitted`, its `sent-while-away` and `dials-wss` FAIL, with `--packed` its `token-renewed` too, and every other row passes;
`withhold-ack` (default mode) has the Claude Code stand-in take each delivery and never answer it or write it in its conversation, so the plugin never reports it as handled: the first Claude Code receive FAILs `not handled` (the host shows it, its place did not move), the later ones FAIL `not handled` or held behind it, and the others, every probe row among them, pass;
`withhold-ack-codex` (default mode) has each Codex stand-in take each message the plugin's `codex queue` hands it and never answer, so that command does not return while the session runs and the plugin never reports the message as handled: the first receive of each Codex session FAILs `not handled`, the later ones FAIL `not handled` or held behind it, and the Oh My Pi and Claude Code ones and every probe row pass;
`manifest-drops-nats-auth` installs the Codex plugin with `NATS_AUTH` taken out of its manifest's `env_vars`, so Codex hands `codex-env`'s server no `NATS_AUTH` and it dials with no credential: `codex-env`'s receives FAIL `not admitted`, naming the manifest, its `sent-while-away` FAILs, and the others pass.
Each exits 1.

In plugins mode, Claude startup normally waits for a successful `envoy_whoami` response before the driver emits `ready:true`.
The `seedless` and `untrusted-hub` controls instead request `--startup-stage transport-initialized` and wait for the separate `transportInitialized:true` signal after the MCP handshake succeeds.
That signal never includes `ready:true` and does not assert an admitted identity.
The driver still handles local `clear`, `deliveries` and inbox operations, so all control rows execute and retain their documented failures.
A failed MCP handshake still refuses startup.

| input | default | meaning |
| :--- | :--- | :--- |
| `--database-url`, else `LEGION_TEST_PG_DSN`, else `DATABASE_URL` | none: refused | the loopback Postgres server `dev-stack.sh` creates and drops its fixture databases on; the final forwarded `--database-url` option wins when nonempty, otherwise selection falls back to the environment. The effective value is checked with `require_loopback_env --reject-sslpassword` after clearing `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`, before host setup or starting `dev-stack.sh`. Prefer an environment variable when the URL holds a password. |
| `NATS_CALLOUT_SESSIONS_CONTROL` | unset | `seedless`, `untrusted-hub`, `withhold-ack`, `withhold-ack-codex` or `manifest-drops-nats-auth`, the negative controls |
| `NATS_CALLOUT_SESSIONS_EVIDENCE_DIR` | a fresh directory under `TMPDIR` | kept and printed: `dev-stack.log`, `stack-logs/` (every server's log, each restarted one's earlier log beside it), `client-logs/` (each client's stdout and stderr, the channel server's stderr, the build, pack and install logs, and the Codex stand-ins' transcripts and hook logs), `answers/` (each send's answer, the read service's report of each mailbox and the probe's output) and, with `--real-hosts`, `sessions/` (each host's transcript and logs); under `bazel test` the logs are in the test's outputs instead, as below |

Under `bazel test`, the script writes each log in the test's undeclared outputs while the run goes, so a run that its deadline kills keeps the lines written until then.
Each server's log is in `stack-logs/` there, the directory that the script names to `dev-stack.sh` as `DEV_STACK_LOG_DIR`.
`client-logs/` there holds each client's stdout and stderr (`<label>.out`, `<label>.err`), the Oh My Pi client's notices (`omp-notices.log`, a line for each notice as it comes, so a run whose session got none has no such file), the channel server's stderr (`claude-channel.err`), each Codex stand-in's MCP server stderr (`codex-*-server.err`) and the logs of building the stand-in and building and packing the Codex plugin (`build-codex-client.log`, `build-codex-envoy.log`, `pack-codex-envoy.log`).
With `--real-hosts` it also holds the logs of packing pi-envoy (`pack-pi-envoy.log`), building claude-envoy (`build-claude-envoy.log`), installing each real Codex's plugin (`codex-*-install.log`) and starting its tmux server (`codex-*-tmux.log`).
The evidence directory keeps the rest, because CI keeps a test's outputs as artifacts that anyone can download: `dev-stack.log`, whose banner prints the stack's listener and Dispatch tokens, `answers/`, the Codex stand-ins' transcripts and hook logs (`codex-*-hooks.jsonl`, each hook's command, exit status, stdout and stderr) in its `client-logs/` and, with `--real-hosts`, `sessions/` and the logs of building `legion` (`build-legion.log`) and installing Claude Code (`npm-claude-code.log`) in its `client-logs/`.
`go build` can print a module proxy's URL with its user name, and with its password when it refuses a redirect, and npm prints a registry's notices unredacted and hides a URL's password only where the URL stands alone, so either log can print a credential.
The script copies the transcripts, the hook logs, those two logs and `sessions/` there at teardown, so a run that its deadline kills leaves them where they were written, which no artifact keeps.

The default needs `go` (unless `--binaries` names the stack's binaries), Bun with the checkout's dependencies, `psql`, `curl`, `jq` and `python3`.
`--real-hosts` also needs `npm` and `tmux`.
No `AGENT_SECRETS_*`, `DISPATCH_*`, `ENVOY_*`, `NATS_*`, `OMP*`, `PI_*`, `ANTHROPIC_*`, `CLAUDE_*`, `CODEX_*` or `OPENAI_*` variable of the caller reaches anything the run starts; with `--real-hosts` each model key reaches its hosts' environments alone, never an argv.
Exit status: 0 every check passed; 1 a check failed (`FAIL <check>: …`); 2 refused (an input or tool is missing, a pin does not match, or the stack or a client did not start).
