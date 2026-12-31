# lib/codex-host.sh

The Codex CLI sessions of [`nats-callout-sessions.sh`](../nats-callout-sessions.md#nats-callout-sessionssh) and of [`envoy-session-delivery.sh`](../envoy-session-delivery.md#envoy-session-deliverysh) `--serve`, which both source it.
For `nats-callout-sessions.sh` it keeps the Codex sessions' lifecycle, and the script keeps the checks and the one table of how each session is told its credential and what each control changes (`told`, `withholds`, `manifest_drops`), which it reads.
`codex_pack` builds and packs the Codex plugin of the checkout as the release does (`codex_build_market`), takes the control's variables out of its manifest's `env_vars`, and in the default mode compiles the stand-in `codex` (`packages/pi-envoy/scripts/role-takeover/codex-client.ts`).
After `codex_pack`, `nats-callout-sessions.sh` adds `BUN_OPTIONS` to the test copy of the Codex manifest in stand-in mode so the plugin server receives the preload for the 250 ms redial wait.
[`envoy-session-delivery.sh --codex`](../envoy-session-delivery.md#envoy-session-deliverysh) sources this file for `codex_pack` alone, with `root` set to its plugins tree, `hosts` to `plugins` and no `manifest_drops`, and starts its one Codex session itself.
`codex_start` starts each Codex session and makes its first prompt: under the stand-in in the default mode, and as the pinned Codex CLI in a tmux server of its own with `--real-hosts`.
That tmux is `$host_bin/tmux`, the real one the caller linked there ([`lib/host-tools.sh`](./host-tools.md#libhost-toolssh)), since each session runs under a HOME of its own.
`codex_stop` keeps each real Codex's terminal in the evidence and quits it (`codex_interrupt` for every session, then `codex_reap` for every session), and `codex_clean` keeps the stand-ins' transcripts and hook logs in the evidence and removes the real sessions' Codex homes and sockets.
Sourced, never run: it defines functions and starts nothing of its own.

The steps of one real Codex session's life are functions of their own: `codex_pack`, `codex_start` and `codex_stop` call them for `nats-callout-sessions.sh`, and `envoy-session-delivery.sh` calls them one by one for its one Codex session, built from its plugins' tree into a Codex home of that session's own.
They ask of their caller only `work`, a directory holding `logs/`, the variables `codex_bin`, `codex_base_url`, `codex_model`, `codex_market_name` and `tmux_bin` where each uses them, and a `fail` that exits.

- `codex_build_market TREE [DIST]` builds `TREE`'s `packages/claude-envoy` as the release does (`scripts/build.ts --codex-out`, then `bun pm pack`, logged in `logs/build-codex-envoy.log` and `logs/pack-codex-envoy.log`) and unpacks the tarball into a marketplace of the run's own, `$work/codex-market`: `TREE`'s `.agents/plugins/marketplace.json` with the plugin's npm source swapped for the unpacked directory.
  `DIST`, when given, is a `dist/` its caller already built from `TREE`, which `build.ts` copies (`--dist`) rather than bundling the plugin again; `codex_pack` gives none, so it bundles afresh.
  It sets `codex_plugin`, `codex_manifest`, `codex_market_name` and `codex_plugin_version`.

- `codex_config CODEX_HOME CWD PROVIDER ENV_KEY` writes `CODEX_HOME/config.toml`: Codex runs `codex_model` on `codex_base_url` with the Responses wire API, through a provider of its own named `PROVIDER` (a bare TOML key) whose key is in the variable `ENV_KEY` names, so the key is in Codex's environment and never in an argument or a file of Codex's.
  It asks no approval, runs commands read-only and trusts `CWD`, so no screen of Codex's start waits for an answer about them.

- `codex_install_plugin LABEL CODEX_HOME HOME TMP LOG` installs the plugin into `CODEX_HOME` from the run's marketplace with `codex plugin marketplace add` and `codex plugin add`, run with `HOME`, `TMP` as `TMPDIR` and nothing else but `PATH`, their output appended to `LOG`.
  Codex refuses its helper binaries in a Codex home under `TMPDIR`, so `TMP` must not hold `CODEX_HOME`.
  It reads `codex_bin`, `codex_market_name`, `codex_plugin_version` and `codex_manifest`, and fails, naming the session `LABEL`, unless Codex installed a copy of the packed manifest.

- `codex_composer SOCKET` is true once the Codex in the tmux server on `SOCKET` shows its prompt and has loaded its model, so it takes what is typed.

- `codex_ready SOCKET` is true once `codex_composer SOCKET` is, and false while Codex shows the screen of its start for a model it would replace.
  It answers that screen once for each `SOCKET`, with `2`, "Use existing model", so the session keeps `codex_model`, the model its `config.toml` names and its caller held the route to.
  `codex_start` waits with it for each session of `nats-callout-sessions.sh` with `--real-hosts`, and `envoy-session-delivery.sh` for its one Codex session.

- `codex_pane_tail SOCKET` prints the last 15 lines that Codex's terminal on `SOCKET` shows, on one line, for a failure to quote.

- `codex_first_prompt SOCKET` types the session's first prompt, a turn of its own, into that terminal: Codex runs SessionStart at a session's first prompt.

- `codex_home_record CODEX_HOME` prints the record the plugin's SessionStart hook wrote for the real session of that Codex home, which names the session id Codex minted and its rollout transcript; `codex_record LABEL` is the same for a session of `nats-callout-sessions.sh`.

- `codex_interrupt SOCKET PANE` keeps that Codex's whole terminal in the file `PANE`, then sends two Ctrl-C, which quit Codex and close its plugin's MCP server's standard input, so the server deregisters its session.

- `codex_reap SOCKET` waits up to 15 s for that Codex to quit, then kills its tmux server.
