# envoy-session-delivery.sh

- `envoy-session-delivery.sh`

  every Envoy event reaches a real Oh My Pi session and a real Claude Code session under `legion claude-bridge` exactly once
  — agent sends and Dispatch messages, comments on a followed Dispatch issue (in their publish order), role publishes through the listener, core role publishes through the role lane, and a publish to the team topic both sessions follow
  — also when it was published while the session was killed and resumed, its NATS connection was cut, either of two listeners was killed, or Dispatch was SIGKILLed right after its writes, all built from the checkout and run in an issue pod;
  and a message stored on a session's own agent subject before that session first registers reaches it once;
  with `--build-from` an earlier revision's listener and plugins show the losses under a session restart.
  The listener Dispatch sends through names Dispatch's principal and Dispatch presents its identity there, so every Dispatch message must arrive once in every window but d, whose killed listener Dispatch cannot reach.
  Manual, never CI.

  `--serve` runs the same stack and leaves it up instead of driving the windows, which is how a check that drives a browser gets a live stack to open.
  It serves Dispatch's web app built from the checkout: the build `SESSION_DELIVERY_WEB_DIST` names, else one it builds itself.
  Each session it starts uses a Dispatch-enabled `envoy.json`, so a person's Send from the page can reach the session as that person's own turn.
  The script prints the Dispatch URL, Agents page, each session's ID and transcript, Claude Code's `CLAUDE_CONFIG_DIR` and Codex's `CODEX_HOME` where they run, database name, and evidence directory.
  When Claude Code runs, restart only it by running the printed `kill -USR1 <pid>` command, including when you run `--serve --plugins-from <rev>`.
  The script resumes Claude Code with the same session ID and transcript, without publishing test events or restarting another session or Dispatch.
  Wait for `Claude Code restart complete:` before reopening its live view.
  `--serve --real-sessions` runs every session real and as a deployed session runs, a Codex CLI session among them, and `--codex-plugins-from` moves that Codex thread across plugins.
  `--serve --sessions <list>` starts only the sessions it names, from `pi`, `cc` and `codex`; `codex` is a real Codex CLI session, the `.codex-pin` release installed from npm and held to pinned integrities, whose model route a one-turn preflight holds to the key first.
  See the [full guide](#envoy-session-deliverysh) for sign-in, logs, sockets, inputs and evidence.

  The browser those checks drive is Playwright's own, kept on the issue's own volume rather than on the container's disk, which is small enough that filling it evicts the pod.
  From `packages/dispatch`, once per pod:

  ```sh
  PLAYWRIGHT_BROWSERS_PATH="$TMPDIR/ms-playwright" bunx playwright install chromium
  ```

  That installs Chrome Headless Shell 156.0.8078.4 under that directory, and a run that exports the same `PLAYWRIGHT_BROWSERS_PATH` launches it with no `executablePath` of its own.
  No script CI runs downloads it

INFRA-594's live proof: every Envoy event reaches a real Oh My Pi session and a real Claude Code session exactly once, also when it was published while the session, its NATS connection, either listener or Dispatch was down, and when it was stored for a session before that session first registered (INFRA-771).
Manual: it needs a model provider and is never wired into CI.

```bash
ANTHROPIC_BASE_URL='https://<model-gateway>' \
LEGION_TEST_PG_DSN='postgres://postgres@127.0.0.1:<port>/postgres?sslmode=disable' \
  bash scripts/e2e/envoy-session-delivery.sh     # → "ENVOY SESSION DELIVERY: PASS …", exit 0

# Negative controls: the listener and both plugins of an earlier revision.
… bash scripts/e2e/envoy-session-delivery.sh --build-from c3d09eec --expect-lost agent,issue,role
… bash scripts/e2e/envoy-session-delivery.sh --build-from 926040d9048572765639e56d516226b822288b46 --expect-lost role

# The rollout state production meets first: this checkout's hub with the plugins of the release
# before it.
… bash scripts/e2e/envoy-session-delivery.sh --plugins-from origin/main

# The upgrade: the sessions start on the plugins of <rev> and are resumed on this checkout's, so
# one session's own life crosses the release — the move every Legion worker makes when its image
# is re-pinned. Only with disruption a, which is the window it upgrades in.
… bash scripts/e2e/envoy-session-delivery.sh --disruptions a --resume-plugins-from origin/main
```

By default, the run uses the Legion role pod's projected model gateway token at `/var/run/operator/token`.
It requires the gateway URL for each selected client.
It gives Oh My Pi and Claude Code one authenticated loopback proxy, and Codex its own.
The proxies reread the token file before each upstream request, including after the pod replaces the file.
A missing or invalid token fails the request without sending it upstream.
The clients receive only the temporary credentials for those loopback proxies, not the projected token.
Set `SESSION_DELIVERY_MODEL_KEY_FILE` to a different file to use a static credential.
The script reads that file once and supplies its value only to the selected clients and the Codex preflight.
The run refuses (exit 2) a missing, unreadable or empty credential file at setup.
`--native-attachments` uses a scripted loopback model and reads no model credential.
Under `--real-sessions` the Codex session calls the Responses API at `ANTHROPIC_BASE_URL`'s `/v1`: through a proxy of its own with the projected token, or directly with a static credential, which it gets alone, as `SESSION_DELIVERY_CODEX_MODEL_KEY`.

`--services-only` starts Dispatch, both Envoy listeners, the local identity issuer and NATS, then waits for termination.
It starts no agent, needs no model credential or `socat`, and builds no web app.
Set `SESSION_DELIVERY_EVIDENCE_DIR` to an empty directory if a caller needs a known path to `services.json`.
The manifest is written when the local stack and its fixture issues are ready.
It gives the Dispatch URL, the listener URL, the NATS URL, the local person and fixture issue, and the path of a private agent token file.
Send SIGTERM to the script to stop its processes, remove the token file and drop its database.

For browser requests under `--serve`, send `X-Dispatch-User: live-delivery`.
In Playwright, set it in `extraHTTPHeaders`.
The local stack trusts this header through `DISPATCH_IDENTITY=header:X-Dispatch-User` and `DISPATCH_IDENTITY_HEADER_TRUSTED=1`.

Only `--serve` accepts `--log-model-requests`.
It enables logging on the Oh My Pi and Claude Code proxy, or starts that proxy for a static credential.
It writes one JSON line per request to `logs/model-requests.jsonl` in the evidence directory: header names, the model and the thinking configuration, but no header values or messages.
Codex requests are never included.

The printed `kill -USR2 <pid>` restarts only Oh My Pi: a SIGKILL, then `omp --resume <session file>` under the same session ID, done at `Oh My Pi restart complete:`.
`touch <evidence>/pi-clean-restart` restarts Oh My Pi as a pod's worker shim stops its agent instead (`terminate` in `packages/daemon/internal/shim/shim.go`): SIGTERM to `omp` alone, up to the shim's grace for it to exit, then SIGKILL to `omp`.
The grace is `shim.DefaultGrace`, which the run reads from this checkout's `shim.go` at setup, the grace `legion worker-shim` runs with (`workerShimGrace` in `packages/daemon/cmd/legion/worker_shim.go`).
Before the SIGTERM the run counts the records the transcript holds; once `omp` has ended it looks after them for the `session_exit` record Oh My Pi appends as it exits (`#recordSessionExit` in the pinned release's `session/agent-session.ts`), which it writes once the session holds an assistant reply or a call left pending.
So an earlier stop's `session_exit` never counts, and this stop's counts whatever record follows it.
A count it cannot read, as where the SQL session's row cannot be read, fails the run with the reason before the SIGTERM, since a count of none would let an earlier stop's `session_exit` pass for this one's.
Then it resumes the session as the kill path does.
It is done at `Oh My Pi clean restart complete:`, which says how `omp` ended, its exit status and seconds or that it outlived the grace, and quotes the data of the `session_exit` this stop wrote, or says it wrote none and names how many records came since and the type of the last, or that the transcript could not be read after the SIGTERM.
Under `--conversation-fixtures`, each restart, a clean one too, writes `conversation.json` again, with the restarted session's new logs, the bridge's inbox and each session's launch count, which a driver waits on.
A Claude Code restart names the new bridge's inbox and never again a socket an earlier bridge left behind; an Oh My Pi restart leaves the bridge running and names its inbox unchanged.

`--codex`, which only `--conversation-fixtures` takes, adds a Codex CLI session with no model.
The plugins tree's codex-envoy is packed as the release packs it ([`codex_pack`](./lib/codex-host.md#libcodex-hostsh)) and installed where Codex installs it, under this checkout's stand-in `codex` (`packages/pi-envoy/scripts/role-takeover/codex-client.ts`), whose first prompt opens a session under an ID the script chose.
Its `envoy.json` names listener `shared`, natsd and the run's own Dispatch with its agent token.
`conversation.json` names the session's ID, its rollout, its Codex home, the installed plugin and the plugin's state directory, and the stand-in's input, output and logs, so a driver can write rollout lines and run the plugin's `PostToolUse` hook as Codex does.
The stand-in stops with the other sessions.

`--real-sessions`, which only `--serve` takes, makes every session a real one, kept up for a browser, each with its plugin built from the plugins tree and run as a deployed session runs:

- Oh My Pi as a deployed pod's `omp --mode rpc` runs it: every built-in tool, `todo` and `task` among them, its own thinking, skills, rules and LSP, and no settings overlay, so `async.enabled` and `bash.autoBackground.enabled` are the binary's own defaults, which the banner reads with `omp config get` in the session's home;

- Claude Code at the worker image's pin, which `SESSION_DELIVERY_CLAUDE_CODE` may not change, on `SESSION_DELIVERY_MODEL`, with what `claudelaunch.Environment` gives a deployed pane: background tasks on and `CLAUDE_CODE_DISABLE_CRON=1`.
  Nothing sets `CLAUDE_CODE_ENABLE_TASKS` or `CLAUDE_CODE_ENABLE_TODO_TOOLS`, since the run clears every `CLAUDE_*` variable of its caller, so the model keeps its own to-do tools;

- the Codex CLI `.codex-pin` names, on `SESSION_DELIVERY_CODEX_MODEL` through the model gateway's Responses API, with its default tools and features, in its own terminal under tmux, with codex-envoy installed as [`lib/session-delivery-codex.sh`](./lib/session-delivery-codex.md#libsession-delivery-codexsh) says.

Each session's system note asks it to do what each message asks, with the tools it needs.
The banner names each session's model and settings and how to send each one a prompt: a `{"type":"prompt","message":…}` line into Oh My Pi's standard input fifo or into the Claude Code bridge's, and a line typed in Codex's terminal.
For Codex it also prints the thread's id and rollout, `CODEX_HOME`, the plugin's state directory, how to attach to the terminal, a hand-run `codex queue` and a `curl` that sends the thread an agent's card.
It needs `ANTHROPIC_BASE_URL`, and it is not given with `--conversation-fixtures`, `--native-attachments`, `--codex` or a `--sessions` other than `pi,cc` (exit 2), since it starts a Codex session of its own.
With `--plugins-from <rev>`, every session's plugin is built from `<rev>`, codex-envoy's too.

`--pi-sql-session`, which only `--real-sessions` takes, adds a second Oh My Pi session, `pi-sql`, beside the default one.
It runs as the `--real-sessions` Oh My Pi runs, with the same plugin, argv, model, tools, thinking, skills, rules and LSP and no settings overlay, in a home, working directory, stdin fifo, NATS proxy and role of its own under `sessions/pi-sql/`.
It keeps its session in SQL storage, as a deployed pod's Oh My Pi does: it gets `OMP_SESSION_STORAGE=sql` and `OMP_SESSION_SQL_DSN_FILE`, the two variables a pod's runtime sets (`packages/daemon/internal/runtime/sandbox/manifest.go`), and no other storage setting.
That file, `sessions/pi-sql/config/session-dsn` with mode 0600, holds the `postgres://` URL of a database of the run's own, `<Dispatch's database>_omp_sessions`, made beside Dispatch's on the server `LEGION_TEST_PG_DSN` names.
The URL comes from `run_database_postgres_url_env` in [`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh), the `--url` mode of [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy), since Bun's SQL client takes no keyword/value string.
`setup` refuses a DSN that URL cannot carry: one that sets a keyword other than the host, port, user, password, database and `sslmode`, or a port that is no number.
Oh My Pi makes its tables there, and its CLI claims every session it writes (`claims: true` in the pinned release's `session-storage-config.ts`), so the session is rows of `omp_session_files` held by a lease row of `omp_session_leases`, and the session file `get_state` names is that row's key, not a file.
A resume carries `OMP_SESSION_EXCLUSIVE=1`, as a pod's resume does, so it keeps the session's id or exits.
The session gets the default session's setup prompt and registers at listener `shared` with the run's Dispatch on, as the other sessions do.
The banner names it, and the run writes `conversation.json`, as `--conversation-fixtures` does, naming the session as `piSql`: its `id`, `transcript` (the row's key), `home`, `fifo`, `rpcLog`, `stderr`, `storage`, `database` and `dsnFile`, with its launch count as `launches.piSql`.
Nothing in this repository reads `piSql`: it is there so that a person or a browser drive can open the live view of an Oh My Pi session kept in SQL storage, as a deployed agent's is.
`touch <evidence>/pi-sql-restart` SIGKILLs it and resumes it under the same id, done at `Oh My Pi on SQL restart complete:`, and writes the manifest again.
`touch <evidence>/pi-sql-clean-restart` restarts it as `pi-clean-restart` restarts the default session, reading its records from its row, done at `Oh My Pi on SQL clean restart complete:`, and writes the manifest again.
The session's rows go with its database, so teardown writes them into the evidence directory before it drops that database.
In order: it stops every process the run started, removes Dispatch's identity token, its private directories under `/tmp` and the DSN file, and drops Dispatch's database.
It then writes each table the session's database lists in schema `public`, where the store makes every table of its own (`PG_SCHEMA` in the pinned release's `session/sql-session-storage.ts`), into `sessions/pi-sql/stored/<table>.jsonl`, one JSON line per row as PostgreSQL's `to_jsonb` writes it.
The list comes from the database, not from the script; at the pin it is these six, each holding what the release's own comments say:

- `omp_session_files.jsonl`: one row per stored session file, keyed by `path` (the session file `get_state` names), with the text of its last whole write as `content`, its `byte_len`, `mtime_ms` and title;

- `omp_session_files_parts.jsonl`: the text appended to each file since that write, by `path` and `start_offset`;

- `omp_session_files_blobs.jsonl`: one row per blob a session references and cannot draw again, such as a picture's bytes, by `sha256`, with its `content` as hex text, its `byte_len`, `mime_type` and `created_ms`;

- `omp_session_files_refs.jsonl`: one row per session `path` and blob `sha256` its transcript names;

- `omp_session_files_ids.jsonl`: one row per stored file whose header names a session, its `path` and that `session_id`;

- `omp_session_leases.jsonl`: the claims still held, one row per `session_id`, with the `holder`, `host`, `pid` and heartbeat; a session that stopped cleanly has released its own.

Beside them it writes `sessions/pi-sql/stored/transcripts.jsonl`, one line per row of `omp_session_files`: its `path` and the session's whole stored text as `text`, the row's content then its parts in `start_offset` order.
Last it drops the session's database, also when a table could not be read, which it names on stderr with the log `logs/pi-sql-rows.log`.

`--codex-plugins-from <rev>[,<rev>...]`, which only `--real-sessions` takes, runs the one Codex thread, in one Codex home with one plugin state directory, on several codex-envoy plugins in turn: the one built from each `<rev>` in order, then the plugins tree's.
`touch <evidence>/codex-next` stops Codex and installs the next plugin, leaving Codex stopped so that the state directory can be changed between two plugins.
Each install, the first among them, writes which stage's build is installed, and why it failed where it did, to `<evidence>/codex-plugins.json` ([lib/session-delivery-codex.sh](./lib/session-delivery-codex.md#libsession-delivery-codexsh)).
`touch <evidence>/codex-resume` then runs `codex resume <thread>` on it, done at `Codex restart complete:`.
`--resume-plugins-from` drives the windows and is not given with `--serve`.

`--sessions <list>` names the sessions the run starts, from `pi`, `cc` and `codex`, each at most once and separated by commas; the default is `pi,cc`.
[`lib/select-sessions.sh`](./lib/select-sessions.md#libselect-sessionssh) holds that grammar, which [`relay-too-large-sessions.sh`](relay-too-large-sessions.md#relay-too-large-sessionssh) shares.
The publishing run judges Oh My Pi and Claude Code together, so without `--serve` any other set is refused (exit 2).
Under `--serve`, only the named sessions start, are waited for (each registered with listener `shared` and reporting `delivery` `consumer`), and appear in the banner.
The banner's `restart Claude Code` line and the `USR1` restart exist only when `cc` is named.
The `restart Oh My Pi` and `clean restart` lines, the `USR2` restart and `pi-clean-restart` exist only when `pi` is named.
`--conversation-fixtures`, and so `--codex`, takes no `--sessions` other than `pi,cc` (exit 2): its fixtures drive those two sessions, and `--codex` adds its stand-in beside them.
`--real-sessions`, and so `--pi-sql-session` and `--codex-plugins-from`, takes no `--sessions` other than `pi,cc` (exit 2): it runs those two beside a Codex session of its own.
`--log-model-requests` is refused when neither `pi` nor `cc` is named, since only those two use its proxy.
`--no-session-persistence` is refused when `cc` is not named.
A run that names no `codex` and gives no `--real-sessions` reads none of the Codex inputs, needs neither `npm` nor `tmux`, and installs, builds and starts nothing of Codex's.
Except in `--services-only` mode, every run builds pi-envoy, claude-envoy and the bridge and checks Oh My Pi and Claude Code, whichever sessions it starts.

`codex` is a real Codex CLI session on listener `shared`, the counterpart of the Claude Code session.
Before anything is built or started, the run refuses (exit 2) a missing `SESSION_DELIVERY_CODEX_BASE_URL` or `SESSION_DELIVERY_CODEX_MODEL`, naming the missing input.
It also refuses a base URL that [`lib/model-endpoint.sh`](./lib/model-endpoint.md#libmodel-endpointsh)'s `model_base_url_refusal` refuses, a `.codex-pin` whose first field is not `0.171.0`, the release `packages/dispatch/e2e/acceptance/outside-agent-codex-install.sh` pins, and a missing `npm` or `tmux`.
Before any session starts, that file's `codex_install_pinned`, which installs the outside agent's Codex leg's Codex too, installs Codex with `npm install --prefix <evidence>/codex --no-save --no-audit --no-fund --ignore-scripts --loglevel=error @openai/codex@0.171.0`.
Before any installed code runs, it compares the integrity npm's hidden lockfile (`codex/node_modules/.package-lock.json`) records for `node_modules/@openai/codex` and `node_modules/@openai/codex-linux-x64` with the two values that file pins.
It then runs the native binary, `node_modules/@openai/codex-linux-x64/vendor/*/bin/codex` and never npm's node wrapper, with only `PATH` and `HOME`, and requires `--version` to print `codex-cli 0.171.0`.
A failed install, a missing or different integrity, a missing binary or another version fails the run (exit 1).
Its one line names npm's log under `logs/` for a failed install or a missing binary, the lockfile with the integrity it recorded and the pinned one for an integrity, and the binary with what it printed and its log under `logs/` for another version; it quotes none of those logs.

The model preflight uses the same base URL and client credential the session will use: the loopback proxy in projected mode and `SESSION_DELIVERY_CODEX_BASE_URL` directly with an explicit static credential file.
`GET <base>/models` must answer 200 and list the model.
Then one non-streaming `POST <base>/responses` of `{"model": <model>, "input": "Reply with the one word: ready.", "stream": false}` must answer 200 with `status` `completed`, no `error`, and an assistant message whose `output_text` is not empty.
The key reaches curl in a 0600 header file in a private directory under `/tmp`, which the preflight removes when it returns.
Any other answer fails the run before any session starts, naming the method, the URL, the HTTP status and the file that keeps the answer; the answer itself is never printed, since an endpoint may quote the key in it, and no other key is tried.

codex-envoy is built and packed from the tree the other plugins come from, as `release.yaml` packs it (`scripts/build.ts --codex-out`, then `bun pm pack`), by [`lib/codex-host.sh`](./lib/codex-host.md#libcodex-hostsh)'s `codex_build_market`.
Its build copies the `dist/` the run already built for claude-envoy from that tree (`--dist`), so the plugin's bundles are built once.
Codex's own `codex plugin marketplace add` and `codex plugin add` install it from a marketplace of the run's own into the session's own Codex home, `sessions/codex/codex-home`, beside its own `HOME` and outside its `TMPDIR`.
Its `envoy.json` names listener `shared`, a proxy of its own and, under `--serve`, this run's Dispatch with the agent token, as the Claude Code session's does.
Its `config.toml` uses the Responses wire API and `SESSION_DELIVERY_CODEX_MODEL`, with the same base URL as the preflight.
Codex runs in a tmux server of its own, on a socket in that private directory, with the client credential in `LIVE_DELIVERY_MODEL_KEY`, the variable its provider's `env_key` names.
The script puts no credential in a process argument, log, banner line or evidence file of its own.
When Codex shows its screen for a model it would replace, the run answers "Use existing model" ([`lib/codex-host.sh`](./lib/codex-host.md#libcodex-hostsh)'s `codex_ready`), so the session keeps `SESSION_DELIVERY_CODEX_MODEL`.
Its first prompt makes its plugin's SessionStart hook write a record naming the session id Codex minted and its rollout transcript, under `sessions/codex/codex-home`.
The run then waits for that session to register with listener `shared`, and the banner prints its `Codex session`, `CODEX_HOME` and `transcript` lines.
The teardown keeps its terminal in `sessions/codex/pane.txt`, quits it with two Ctrl-C keystrokes, kills its tmux server after 15 s, and kills the Codex process and the tmux server by the pids they had if either still runs.

The evidence directory keeps the Codex session's evidence:

- `logs/codex-npm-install.log`, npm's output;

- `logs/codex-integrity.txt`, the two integrities read from npm's hidden lockfile;

- `logs/codex-version.txt`, the version line, with its standard error in `logs/codex-version.log`;

- `codex-preflight/models.*` and `codex-preflight/responses.*`, each call's request (`.request.json`: the method, the URL, the names of the headers the script sets and the body, never a header's value), its HTTP status (`.status`) and its answer as the endpoint wrote it (`.body`, mode 0600, never printed);

- `logs/build-codex-envoy.log`, `logs/pack-codex-envoy.log` and `logs/codex-install.log`, the plugin's build, pack and install;

- `logs/codex-tmux.log` and `sessions/codex/pane.txt`, the terminal's start and its last screen;

- `sessions/codex/codex-home`, the Codex home, with the SessionStart record under `plugins/data/codex-envoy-<marketplace>/codex-sessions/` and the rollout transcript under `sessions/`.

It runs in an issue pod: no Docker or root, and no tmux unless a Codex session runs: `--sessions` naming `codex` needs one on `PATH`, and `--real-sessions` builds one with `lib/build-tmux.sh` where none is on `PATH`.
It needs `go` (only to build a Go part that no prebuilt input below names), `bun`, `jq`, `curl`, `socat` 1.8.0 or later (its `ACCEPT-FD` address), `setsid`, `psql`, `git`, `tar`, `mkfifo` and `python3` (for [`lib/held-port.py`](./lib/held-port.md#libheld-portpy)), and the checkout's `node_modules` (`bun install`).
A Codex session that `--sessions` names also needs `npm` and `tmux`.
Everything is built from the checkout, by the script itself unless a prebuilt input in the table below names its caller's build of that part:

- `natsd` (`packages/envoy/internal/testnats/cmd/natsd`) with JetStream on a store directory of the run's own;

- `fixturebuckets` (`packages/envoy/internal/testnats/cmd/fixturebuckets`), which provisions the run's NATS server with the buckets a listener copies before either listener starts;

- two listeners, machine id `shared`, where both sessions register, and machine id `dispatch`, the one Dispatch sends through, which names Dispatch's principal (below);

- `dev-oidc-issuer` (`packages/envoy/cmd/dev-oidc-issuer`), the local stand-in for a cluster's ServiceAccount token issuer, which runs for the whole run and writes Dispatch's token into a file of the run's own, rewriting it before it lapses;

- Dispatch (`envoy-dispatch`), on a database the run creates in the Postgres `LEGION_TEST_PG_DSN` names and drops on exit.
  The script starts no Postgres; in a pod, start one as `docs/solutions/testing/the-real-dispatch-stack-runs-inside-a-legion-pod-with-no-postgres-no-docker-and-no-root-INFRA-42.md` says (Dispatch needs pgvector);

- an Oh My Pi session, `omp --mode rpc --no-extensions -e <pi-envoy>`, the plugin packed by [`lib/pack-plugin.sh`](./lib/pack-plugin.md#libpack-pluginsh);

- a Claude Code session, `legion claude-bridge -- claude -p --input-format stream-json
  --output-format stream-json --verbose --replay-user-messages --thinking-display summarized …`,
  configured as `packages/daemon/internal/runtime/tmux/claude.go` configures a Legion pane:
  an MCP config that runs claude-envoy's `dist/envoy-channel.js`, the claude-envoy plugin directory and the implementer's generated plugin directories, `LEGION_CLAUDE_INBOX` from the bridge.
  The claude-envoy plugin is the run's own copy, built from this checkout into its work directory (`packages/claude-envoy/scripts/build.ts --out`), since a pull request's tree carries no fresh `dist/` or `legion/`.
  Claude Code is `bunx --package @anthropic-ai/claude-code@<version> claude`.

- with `--serve --sessions` naming `codex`, a Codex CLI session, the `.codex-pin` release in a tmux server of its own, with codex-envoy packed from the plugins' tree (above).

Each session reads an `envoy.json` naming listener `shared` and, as its only NATS server, a `socat` proxy of its own, which the script can cut, with Dispatch off.
Dispatch reaches NATS through a proxy of its own too.

Listener `dispatch` names Dispatch's principal (`ENVOY_DISPATCH_PRINCIPAL=system:serviceaccount:e2e:dispatch`) and verifies the issuer's tokens (`ENVOY_OIDC_ISSUER`, `ENVOY_OIDC_AUDIENCE`), and Dispatch presents its token (`ENVOY_ACCOUNT_TOKEN_FILE`), as a deployment gives Dispatch its identity: the listener takes a send's source `dispatch` from that principal alone, and Dispatch makes every send on its identity, so a send it makes on no identity or one the listener refuses is a Dispatch message that never arrives.
A listener that verifies identity tokens takes a bearer on every `/v1` call, so listener `dispatch` also takes a shared token of the run's own (`ENVOY_API_TOKEN`), which the script's own sends and publishes through it carry on curl's standard input; listener `shared` takes no credential.
Its restart in window d keeps the same settings.
The notes quote listener `dispatch`'s start line (`listener role marks: …`), which names the principal, at each of its starts, the token's length at each start of Dispatch, and, before the table, listener `dispatch`'s request lines of sends with source `dispatch` by status.
Cleanup removes the token file with the issuer.

Each session gets one setup prompt, which makes it follow `notifications.dispatch.issue.<KEY>.>` and the run's own team topic `notifications.team.live-delivery-<run>`, and hold a role of its own;
the listener's registry is then read to show them, and `GET /v1/sessions` to show each session's `delivery` reading `consumer` — read again with the table, and a failure either time
— so every count below is a count of what a session's own consumer carried.
Then eight windows run, each with one disruption, and every event of the window is published while the disruption holds:

| window | disruption |
| :--- | :--- |
| a | both sessions SIGKILLed (their whole process groups) and resumed under the same id: `omp --resume <session file>`; the bridge again, with `claude --resume <id>` |
| b | both proxies cut, until natsd's `/connz` shows neither session's agent or relay subscription, then restored |
| c | listener `shared` SIGKILLed and restarted |
| d | listener `dispatch` SIGKILLed and restarted |
| e | Dispatch's own NATS connection cut at its proxy, so its outbox cannot publish what the writes commit; Dispatch's writes made and Dispatch SIGKILLed right after they return; the proxy restored and Dispatch restarted, so events committed before the kill are published after the restart; the run prints the stream's stored time of each comment of the window beside the restart time |
| f | none (the control) |
| g | the Oh My Pi session stopped as a clean shutdown stops it, its stdin closed with no signal, so its plugin deregisters and the listener deletes its session consumer, and then resumed under the same id; the Claude Code session stays up |
| h | the Claude Code session SIGKILLed and replaced by one whose id has never registered, with the window's one envelope published on that id's own agent subject, and stored, before it starts |

Every server takes its port from [`lib/held-port.py`](./lib/held-port.md#libheld-portpy), never a port picked free a moment earlier.
natsd binds the client and monitor ports the kernel chooses (`-p -1 -m -1`) on a loopback address of its own (127.0.0.1 off Linux), and the script reads both addresses from its log;
the proxies dial natsd there, and listen on 127.0.0.1 themselves, on their keepers' ports.
Every other server restarts in a window, and a configuration names its port before it first starts:
the sessions' `envoy.json` names listener `shared` and a proxy, and Dispatch's environment names listener `dispatch` and its proxy.
So each serves on a copy of a listening socket a keeper (`held-port.py keep`, one per server) holds for the whole run:
each listener through `ENVOY_LISTEN_FD`, Dispatch through `DISPATCH_LISTEN_FD`, and each proxy as `socat ACCEPT-FD:3,fork` (the helper hands the socket over as descriptor 3).
The keepers use Unix sockets in a short, private directory under `/tmp`, separate from the evidence path.
The script removes that directory after the keepers stop.
A restart serves the same port, and nothing else can take it while the server is down.
A kept port with no server still listens: the kernel queues a connection and nothing answers it.
A client of a server a window has stopped therefore waits rather than being refused, and the script polls every kept port with a timeout (`curl --max-time`, and for a proxy a read of natsd's `INFO` line within 2 s).
Only a listener of a `--build-from` revision that takes no `ENVOY_LISTEN_FD` (`c3d09eec` and `926040d9` take none) binds a number:
it can bind only the `PORT` it is given, so it gets a port picked free below the kernel's ephemeral range, and its restart binds the same number again.

The script creates a separate, short, private directory at `/tmp/envoy-cc.XXXXXXXX` and reuses it across Claude Code restarts.
Claude Code uses this directory as `XDG_RUNTIME_DIR` for its mod socket.
The bridge uses the same directory as its `TMPDIR` for `legion-claude-*/inbox.sock`.
Claude Code and its children still use `sessions/cc/tmp` under the evidence directory as their `TMPDIR`.
The script stops its processes and removes the private directory and both sockets, leaving the evidence in place.

Windows a to g publish these events.
Each event carries a marker of its own in its text:

| kind | events |
| :--- | :--- |
| agent | `POST /v1/messages/send` to each session; a Dispatch message to each session (an aside from a session actor, on a second issue the sessions do not follow) |
| issue | two Dispatch comments on the followed issue |
| role | `POST /v1/messages/publish` to each session's role; a core NATS publish of an Envoy envelope on `notifications.role.<role>`, which the role lane forwards; each is expected once in every window, since a holder that is not live (window g's cleanly stopped session, whose claim stands) gets a `202` kept copy that its registration hands over when it comes back, and only a `404` publish, which kept nothing, is expected 0 times |
| team | `POST /v1/messages/publish` to the team topic both sessions follow, one event counted in both of them; `notifications.team.>` is a stream subject, so the publish is stored and each session's own consumer holds it until that session is back: in window a, which SIGKILLs both sessions, the row must still read 1 for each |

Window h publishes none of them.
Its one event is a core NATS publish of an Envoy envelope on `notifications.agent.<the new Claude Code session id>`, counted in that session alone.
It is a direct core publish rather than a `POST /v1/messages/send` because the listener refuses a send to a session it does not know, and that nothing knew the session yet is the whole case:
the stream captures `notifications.agent.>`, so the envelope is stored while no session of that id exists, and the listener must give the session's consumer the first sequence the stream holds on its own agent subject when it first registers.
An agent subject is one session's alone, so that start is never older than the session itself.
This is what sjawhar/legion#2720's deleted replay sweep did for a brand-new session.

The listener sends go to listener `dispatch`, and to listener `shared` in window d.
Every Dispatch message is expected once, whatever Dispatch answered, in every window but d: Dispatch sends it through listener `dispatch` on its own identity, so one it records failed, a send the listener refused among them, fails the run.
Window d alone kills that listener, by the rig's design, so there Dispatch cannot reach it:
its listener calls wait on the killed listener's kept port (a picked port refuses the connection), so its answer comes after the script's 20 s or records the attempt failed with no envelope.
Nothing was published for such a message, and window d expects it 0 times (`/0` in the table).

After each window, the script waits up to `SESSION_DELIVERY_SETTLE_S` for every marker to reach its session, then `SESSION_DELIVERY_HOLD_S` more for a repeat.
At the end it counts each marker in every transcript the session the event was meant for has had.
A session the run replaces writes a new transcript — window h replaces the Claude Code session — so the windows before the replacement are counted in the transcript it had then, and the run is judged as a whole.
Each later transcript's lines are counted on from the one before it, which the session wrote earlier, so the issue-order comparison reads one rising line number per session.
In the Oh My Pi session file it counts `envoy-message` cards and user messages.
In the Claude Code transcript `<CLAUDE_CONFIG_DIR>/projects/*/<id>.jsonl` it counts user messages (no tool results, no meta lines) and the `queued_command` attachments of prompts Claude Code took during a turn.
It does not count the assistant's replies, Claude Code's `queue-operation` and `api-request-blob` lines, or the plugins' own ledger entries.
The script prints one row per event, with its marker and one count per session.
It then reads the followed issue's comments back from the stream and checks that both transcripts show them in the order the stream stored them, their publish order.
Dispatch's outbox decides that order.
When it differs from the order the comments were written in, the run prints a `note:` line and does not judge it:
after a Dispatch process dies holding an outbox claim, the claimed event waits out the outbox's one-minute claim window while later events of the issue are published (`packages/envoy/internal/dispatch/outbox/publisher.go`, `claimWindow`), and window e shows this.
The run exits 0 only when every count is the expected one and the order holds.
For each wrong count, `wrong-counts.txt` lists every transcript line that carries the marker.

`--build-from <rev>` builds the listener, pi-envoy (packed by that revision's own `lib/pack-plugin.sh`), claude-envoy and the `legion` bridge from `<rev>`, extracted with `git archive <rev> | tar -x` into the run's directory, its `bun install --frozen-lockfile --ignore-scripts`, pack and claude-envoy build run with the `bun` on `PATH` (`c3d09eec` and `926040d9` pin Bun 1.3.14 and both install and pack under 1.4.4).
claude-envoy is that tree's `scripts/build.ts --out` build when its `build.ts` takes `--out`;
a revision whose `build.ts` does not (`c3d09eec` and `926040d9` among them) is from before pull requests stopped committing `dist/`, and its committed `dist/` and `legion/` are used.
natsd, fixturebuckets and Dispatch stay this checkout's.
The bridge's argv carries `--replay-user-messages` only when that revision's `claudelaunch.go` (or, before it existed, `runtime/tmux/claude.go`) does.
`SESSION_DELIVERY_LISTENER_BIN` and `SESSION_DELIVERY_LEGION_BIN` are each, when given, the caller's build of the listener or the bridge from `<rev>`, which the run then does not build.
The script still reads `<rev>`'s source for how the listener takes its port and for that argv, so each of the two must be built from that tree.
`--expect-lost <kinds>` (`agent`, `issue`, `role`, `team`) turns the run into a negative control:
it exits 0 only when every event of those kinds in window a counted 0 in both sessions.
It prints the rest of the table and does not judge it.
Main before sjawhar/legion#2228 (`c3d09eec`) loses agent, issue and role events under a session restart.
The merge-forward head of #2228 (`926040d9`) recovers agent and issue events through `POST /v1/replay` and still loses role forwards.

`--plugins-from <rev>` builds pi-envoy and claude-envoy from `<rev>`, as `--build-from` builds them, and leaves the listeners, natsd, fixturebuckets, Dispatch and the bridge this checkout's:
the mixed rollout, a hub already updated serving a session that still runs the plugins of the release before it.
`--build-from` and `--plugins-from` each name the tree the plugins come from, so the run takes one or the other.
The listener this checkout builds refuses a registration it can give no session consumer before it writes anything, by the reason the canonical list holds (`ErrorWireSchema.reason`, `packages/envoy-client/src/transport.ts`), so `--plugins-from` names a tree whose plugins ask for one;
a tree from before they did is run with `--build-from`, which serves it the listener of its own revision.

`--disruptions a,c` runs only the windows named, any subset of `a` to `h`.
A subset that publishes no comment of the followed issue (`h` alone) has no comment order to compare, and the run says so rather than judging it.
It says so only on the evidence of its own `events.jsonl`, read back and holding no issue event: a record the run cannot read is named and fails the run, since it tells nothing about what was published.

| input | default | meaning |
| :--- | :--- | :--- |
| `LEGION_TEST_PG_DSN` | required | a loopback Postgres with pgvector; the run creates and force-drops a database of its own there with `psql`, gives Dispatch the connection string [`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `run_database_url` rebuilds for that database, and refuses the DSN in `setup`, before any build or service, when [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy) refuses the host or the rebuild; under `--pi-sql-session` it creates and force-drops a second database there, Oh My Pi's sessions database, whose `postgres://` URL `run_database_postgres_url_env` gives |
| `SESSION_DELIVERY_MODEL_KEY_FILE` | `/var/run/operator/token` | the projected credential the local proxies reread on every request; another file specifies a static credential |
| `ANTHROPIC_BASE_URL` | required with the projected token for Oh My Pi or Claude Code, with `--log-model-requests`, or with `--real-sessions` | the upstream model endpoint for Oh My Pi, Claude Code and the `--real-sessions` Codex session |
| `SESSION_DELIVERY_CODEX_BASE_URL` | required with `--sessions` naming `codex` | the upstream OpenAI Responses-compatible base URL, including `/v1` |
| `SESSION_DELIVERY_CODEX_MODEL` | required with `--sessions` naming `codex`; `gpt-5.5` under `--real-sessions` | the model the Codex session runs; with `--sessions` naming `codex`, `GET <base>/models` must list it and the preflight's turn runs it |
| `SESSION_DELIVERY_OMP` | `omp` on `PATH`, else `/opt/omp/bin/omp` | the Oh My Pi executable to run; `host_tool` resolves it to a file without shell functions or builtins and replaces a mise shim, then the script makes the path absolute |
| `SESSION_DELIVERY_MODEL` | `claude-haiku-4-5` | both sessions' model (Oh My Pi gets `anthropic/<model>`) |
| `SESSION_DELIVERY_CLAUDE_CODE` | the worker image's pin (`packages/daemon/docker/claude-code/package.json`) | the Claude Code version `bunx` runs; `--real-sessions` takes only that pin |
| `SESSION_DELIVERY_HEARTBEAT_MS` | `10000` | the sessions' `ENVOY_HEARTBEAT_MS` |
| `SESSION_DELIVERY_SETTLE_S`, `SESSION_DELIVERY_HOLD_S` | `60`, `15` | the per-window waits above; window e waits 60 s longer, the outbox's claim window |
| `SESSION_DELIVERY_EVIDENCE_DIR` | a fresh directory under `TMPDIR` | kept and printed: `table.txt` (its first line names the listener tree and the plugins' tree, and, when a prebuilt input is given, each part's source, an input by its path and SHA-256), `events.jsonl` (each event's marker, window, kind, the publisher's answer and the expected count), `logs/` (the builds, natsd, fixturebuckets, both listeners, Dispatch, `dev-oidc-issuer`, the proxies and each port's keeper, `keep-<server>.log`), `ports/` (the keepers' port files) and `sessions/<pi\|cc>/` (each launch's RPC output and stderr, and the transcripts), with `sessions/pi-sql/` under `--pi-sql-session` (each launch's RPC output and stderr, and in `stored/` the tables its database held at teardown); with a Codex session `--sessions` names, also its evidence listed above, `codex/` (npm's install) and `sessions/codex/` |
| `SESSION_DELIVERY_NATSD_BIN` | built here | a prebuilt natsd, which its caller builds from this checkout (`packages/envoy`, `./internal/testnats/cmd/natsd`) |
| `SESSION_DELIVERY_FIXTUREBUCKETS_BIN` | built here | a prebuilt `fixturebuckets`, which its caller builds from this checkout (`packages/envoy`, `./internal/testnats/cmd/fixturebuckets`); it provisions the run's NATS before either listener starts |
| `SESSION_DELIVERY_DISPATCH_BIN` | built here | a prebuilt envoy-dispatch, which its caller builds from this checkout as the test server (`packages/envoy`, `go build -tags testhooks ./cmd/dispatch`) |
| `SESSION_DELIVERY_OIDC_ISSUER_BIN` | built here | a prebuilt `dev-oidc-issuer`, which its caller builds from this checkout (`packages/envoy`, `./cmd/dev-oidc-issuer`) |
| `SESSION_DELIVERY_LISTENER_BIN` | built here | a prebuilt envoy-listener, which its caller builds from the listener tree, the commit `--build-from` names, else this checkout (`packages/envoy`, `./cmd/listener`) |
| `SESSION_DELIVERY_LEGION_BIN` | built here | a prebuilt `legion`, the bridge, which its caller builds from the listener tree, the commit `--build-from` names, else this checkout (`packages/daemon`, `./cmd/legion`) |
| `SESSION_DELIVERY_WEB_DIST` | built here | `--serve` only: Dispatch's web app already built, which its caller builds from this checkout, the directory `bun run build:web` in `packages/dispatch` writes (`packages/dispatch/web/dist`) |
| `SESSION_DELIVERY_MAIN_DISPATCH_BIN`, `SESSION_DELIVERY_MAIN_WEB_DIST` | none | `--serve --conversation-fixtures` only, together: `main`'s envoy-dispatch and web app, which serve a second view of the same sessions beside this build's (c-old-clients step 1), `main`'s Dispatch starting first on the run's one database, NATS and listener and this build's then migrating the database forward; `conversation.json` names its origin (`mainUrl`), its log (`mainDispatchLog`) and both inputs' SHA-256 (`mainDispatchSha256`, `mainWebSha256`), and, with `--plugins-from`, the full commit it resolved to (`pluginsRevision`) |

Each prebuilt input is optional.
A part an input names is used where it is, never copied, and the script does not build it; a part with no input is built by the script from its tree.
The script makes a relative path absolute against the caller's working directory, so a later `cd` cannot change what it names.
Before it builds, writes or starts anything, it refuses (exit 2) a program that does not exist (a symlink to a missing path counts as missing), is a directory or another file that is not a regular file, has no execute permission or cannot be read.
It refuses `SESSION_DELIVERY_WEB_DIST` without `--serve`, since no other mode serves a page, and one that does not exist, is not a directory, holds no regular file `index.html` or holds a file or directory the script cannot read.
It refuses `SESSION_DELIVERY_MAIN_DISPATCH_BIN` or `SESSION_DELIVERY_MAIN_WEB_DIST` alone, or without `--serve --conversation-fixtures`.
The script cannot tell which revision built an input, so it computes each one's SHA-256 in that check, and at the start of `build` it logs one `note` line per input, with its absolute path and SHA-256, for the caller to compare with the hash its own build recorded.
With any input given, the build note, the first line of `table.txt` and the `--expect-lost` verdict name each part's source: an input by its path and SHA-256, every other part by the tree it is built from.
The plugins they name are the ones built from the tree the plugins come from, the commit `--build-from` or `--plugins-from` names, else this checkout.
Under `--resume-plugins-from <rev>` the sessions run those plugins only after window a's resume; they start on `<rev>`'s, which the `upgrade:` note alone names.
A program's SHA-256 is `sha256sum` of the file.
The web directory's is the SHA-256 of the `sha256sum` lines of its regular files sorted by path, the first field of what this prints:

```sh
(cd -- <dir> && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 -r sha256sum) | sha256sum
```

The run isolates caller variables for Dispatch, Envoy, NATS, Oh My Pi, Legion, Claude Code and PostgreSQL.
In `--serve` only, it passes `DISPATCH_RUM_APPLICATION_ID`, `DISPATCH_RUM_CLIENT_TOKEN`, `DISPATCH_RUM_SITE`, `DISPATCH_RUM_ENV` and `DISPATCH_TEST_RUM_INTAKE_ORIGIN` to the local Dispatch process.
Use fixture values and set `DISPATCH_TEST_RUM_INTAKE_ORIGIN` to the origin of a loopback HTTP capture.
The browser sends its batches to Dispatch; Dispatch sends the test batches to the capture.
If any RUM setting is present without a capture origin, `--serve` exits 2 before setup.
The shell trace does not include the RUM values.
`ANTHROPIC_BASE_URL` reaches the sessions alone, and `BUN_INSTALL_CACHE_DIR`, when the caller sets it, reaches `bunx`.
On any exit the run stops everything it started by the pid it was started as (a session or proxy by its process group, and each keeper after the servers) and drops its database; under `--pi-sql-session` it then writes the SQL session's tables into the evidence directory and drops that session's database too.
Exit status: 0 pass, or the negative control holds;
1 a wrong count, an order break or a failed step (`FAIL <step>: …`); 2 refused (an input or tool is missing, or an input is wrong).
Do not edit the script while a run is going: bash reads it as it runs.
