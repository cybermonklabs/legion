# lib/session-delivery-codex.sh

The real Codex CLI session of [`envoy-session-delivery.sh --real-sessions`](../envoy-session-delivery.md#envoy-session-deliverysh), which alone sources it; the script keeps the other sessions, the serve banner's frame and the serve loop, which calls these functions.
Every name it defines starts with `real_codex_`, so none meets a name of [`lib/codex-host.sh`](./codex-host.md#libcodex-hostsh), which the same script sources under `--codex`.
Sourced, never run: it defines functions and starts nothing of its own.

`real_codex_fetch` downloads the platform package of the Codex release `.codex-pin` names from the npm registry's address for that tarball and holds it to its sha512 integrity, which the `codex_linux_amd64` pin holds for linux-x64 and `.codex-pin`'s second word holds for linux-arm64, as `bazel/ci_tools.bzl`'s `npm_pinned_tarball` does.
The pin stands in `MODULE.bazel` or a file it includes, so it reads all of them.
`@openai/codex` itself is a launcher that finds that package's binary, so the binary is what runs, and it must report the pinned version.

`real_codex_build_stages` builds codex-envoy as the release does (`scripts/build.ts --codex-out`, `bun pm pack`) once for each revision `--codex-plugins-from` names, from `git archive <rev> | tar -x` and that tree's `bun install`, and last from the plugins tree, all before anything starts.
It keeps the commit each is built from: the revision, and for the plugins tree the revision `--plugins-from` or `--build-from` extracted it from, else this checkout's `HEAD`, `unknown` where git reads none (`real_codex_tree_commit`).

`real_codex_prepare` makes the session's directories under the evidence directory, `sessions/codex/`.
Codex's `TMPDIR` is beside its Codex home, never above it: Codex refuses to make its helper binaries in a Codex home under its `TMPDIR`.
The Codex home's `config.toml` names the model, a model provider whose `base_url` is the gateway's `/v1` with `wire_api = "responses"` and whose `env_key` is `SESSION_DELIVERY_CODEX_MODEL_KEY`, `approval_policy = "never"`, `sandbox_mode = "danger-full-access"` and the working directory as trusted, and no tool or feature setting, so Codex keeps its default tools.
It also holds what Codex writes itself when a person answers "Use existing model" to the "Meet GPT-6 Sol" prompt it shows for gpt-5.5 (`[notice.model_migrations]` and `[tui.model_availability_nux]`), since that prompt holds the first prompt behind it.
The daemon's own `app-server-daemon/settings.json` turns its updater off (`updater.autoUpdateEnabled`): the daemon otherwise replaces itself with the newest production release five minutes after it starts, which leaves the thread off the pinned release and drops the plugin's server for it.
The `envoy.json` that Codex's `ENVOY_CONFIG_FILE` names holds listener `shared`, natsd and the run's own Dispatch with its agent token.
The run's marketplace is this checkout's `.agents/plugins/marketplace.json` with codex-envoy's npm source swapped for a local directory, added to Codex once, so every plugin installs under one marketplace name and keeps one state directory, `plugins/data/codex-envoy-<marketplace>`.

`real_codex_install` puts one stage's build into that local directory and runs `codex plugin add`, which copies it into the Codex home's plugin cache and leaves the state directory as it is (measured on 0.171.0 with a stand-in plugin: a second `plugin add` of a changed directory replaces the cached copy, and `plugins/data/` stays).
The installed copy must then hold every file of that build, byte for byte (`real_codex_holds_build`).
It trusts the plugin's hooks as a person does in Codex's terminal, through Codex's own app server: `hooks/list`, then `config/batchWrite` of each hook's current hash as its trusted one, and Codex must then list every command hook of the plugin's `hooks.json` trusted.
A hook's hash covers the plugin's content, so each install is trusted again.
After each install, whether it passed or failed, it writes `<evidence>/codex-plugins.json` (`real_codex_record_installed`): each stage's `commit` and `label`; `installed`, the commit of the stage whose build the installed copy holds whole, the stage just installed asked first since two stages can build alike, or `""` where it holds no stage's build; and `problem`, why the install failed, or `""`.
A failed `codex plugin add` leaves the earlier stage's copy, so the record then names the earlier commit, the plugin the thread runs on.
The step-6 driver reads it after each move and fails the move where `installed` is not the stage's commit or `problem` is set ([Step 6's driver](../live-conversation.md#step-6s-driver)).

`real_codex_start` runs Codex's own terminal in a tmux server of its own, its socket in a short directory under `/tmp`: `codex "<first prompt>"` the first time, and `codex resume <thread>` after.
Codex runs the plugin's SessionStart hook, which records the thread for the plugin's MCP server to register, at a thread's first prompt, and `real_codex_session` reads the thread's id and rollout from that record.
The terminal runs as a person runs Codex with codex-envoy, so a line typed there is the person's own, it takes what `codex queue` queues, and the plugin's hooks and MCP server run under it as they do for a person.
A client of Codex's app server of the run's own would give neither a typed line nor a person's terminal.
Codex alone gets the model key, in the variable its provider's `env_key` names; tmux's server and the processes under it hold it in their environment, never in an argument or a file.

`real_codex_stop` quits Codex as a person does, two ^Cs, which close the plugin's MCP server's standard input so it deregisters the thread.
It keeps the terminal as `terminal-<launch>.txt`, stops the tmux server and Codex's app server daemon (`codex app-server daemon stop`), and 15 s later SIGKILLs every process still carrying the Codex home in its environment, so the next start loads its plugin afresh.
The script's teardown runs it too.

`real_codex_next_plugin` (`touch <evidence>/codex-next`) stops Codex and installs and trusts the next stage's plugin, leaving Codex stopped, so the state directory can be changed between two plugins.
`real_codex_resume` (`touch <evidence>/codex-resume`) runs `codex resume <thread>` on the installed plugin and notes `Codex restart complete:` once Codex runs, saying whether the plugin registered the thread again within 90 s.
