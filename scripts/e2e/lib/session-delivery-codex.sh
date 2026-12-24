# shellcheck shell=bash disable=SC2154 # the variables named below are the caller's to set
# lib/session-delivery-codex.sh — the real Codex CLI session of envoy-session-delivery.sh
# --real-sessions: the Codex release .codex-pin names, fetched and held to its registry integrity
# (real_codex_fetch); codex-envoy built from each plugins tree as the release builds and packs it
# (real_codex_build_stages); installed from a marketplace of the run's own into one Codex home, its
# hooks trusted as a person trusts them, and which build is installed then recorded in
# <evidence>/codex-plugins.json (real_codex_install); Codex's own terminal in a tmux server
# of its own (real_codex_start); and, under --codex-plugins-from, the same thread stopped, moved to
# the next plugin and resumed (real_codex_next_plugin, real_codex_resume). The terminal runs as a
# person runs Codex with codex-envoy, so a line typed there is the person's own, the terminal takes
# what the plugin queues (`thread/queue/add`), and the plugin's hooks and MCP server run under it as
# they do for a person. Every name here starts with real_codex_, so none meets
# lib/codex-host.sh's, which the same script always sources.
#
# Sourced, never run: it defines functions and starts nothing of its own.
#
# The caller sets work, repo_root, plugins_tree, plugins_label, codex_plugins_from, heartbeat_ms,
# real_codex_key, dispatch_url, agent_token, nats_url, real_codex_model, real_codex_base_url,
# real_codex_tmux_bin and real_codex_socket_dir, and defines refuse, note, fail, isolated_exec,
# listener_url, registered, instance_id and add_transcript, and the arrays sid, transcript and home.

# The words of Codex's first prompt: Codex runs the plugin's SessionStart hook, which records the
# thread for the plugin's MCP server, at a thread's first prompt.
readonly real_codex_first_prompt="Reply with the one word: ready."
real_codex_stage_dir=()
real_codex_stage_label=()
real_codex_stage_commit=()
real_codex_stage=0
real_codex_running=""
real_codex_launches=0
real_codex_previous_instance=""
real_codex_problem=""

# real_codex_fetch: the platform package of the Codex release .codex-pin names, as
# bazel/ci_tools.bzl's npm_pinned_tarball fetches it: from the npm registry's address for that
# tarball, held to its sha512 integrity, which the codex_linux_amd64 pin holds for linux-x64 and
# .codex-pin's second word for linux-arm64. The pin stands in MODULE.bazel or a file it includes,
# so all of them are read. @openai/codex itself is only a launcher that finds this package's
# binary, so the binary is what runs. Sets real_codex_bin, real_codex_version,
# real_codex_platform, real_codex_integrity and real_codex_reported.
real_codex_fetch() {
  local pin_integrity triple url archive digest release=$work/codex-release modules
  read -r real_codex_version pin_integrity _ <"$repo_root/.codex-pin" || refuse "could not read $repo_root/.codex-pin"
  [[ "$real_codex_version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || refuse ".codex-pin names '$real_codex_version', not a version"
  case $(uname -m) in
  x86_64)
    real_codex_platform=linux-x64 triple=x86_64-unknown-linux-musl
    mapfile -t modules < <(sed -n 's#^include("//\([^:"]*\):\([^"]*\)")$#\1/\2#p' "$repo_root/MODULE.bazel")
    real_codex_integrity=$(sed -s -n "/name = \"codex_linux_amd64\"/,/^)/s/.*\"${real_codex_version//./\\.}\": \"\\(sha512-[^\"]*\\)\".*/\\1/p" "$repo_root/MODULE.bazel" "${modules[@]/#/$repo_root/}")
    ;;
  aarch64 | arm64) real_codex_platform=linux-arm64 triple=aarch64-unknown-linux-musl real_codex_integrity=$pin_integrity ;;
  *) refuse "Codex $real_codex_version publishes no Linux build for $(uname -m)" ;;
  esac
  [[ "$real_codex_integrity" == sha512-* ]] ||
    refuse "no sha512 integrity for @openai/codex@$real_codex_version-$real_codex_platform: the codex_linux_amd64 pin of MODULE.bazel or a file it includes holds linux-x64's, .codex-pin's second word linux-arm64's"
  url="https://registry.npmjs.org/@openai/codex/-/codex-$real_codex_version-$real_codex_platform.tgz"
  archive=$release/codex-$real_codex_version-$real_codex_platform.tgz
  mkdir -p "$release/home" "$release/codex-home" "$release/tmp"
  curl -fsSL --retry 3 -o "$archive" "$url" >>"$work/logs/codex-release.log" 2>&1 ||
    fail "could not download $url; see $work/logs/codex-release.log"
  digest=$(python3 -c 'import base64, hashlib, sys
h = hashlib.sha512()
with open(sys.argv[1], "rb") as f:
    for chunk in iter(lambda: f.read(1 << 20), b""):
        h.update(chunk)
print("sha512-" + base64.b64encode(h.digest()).decode())' "$archive") || fail "could not compute the sha512 of $archive"
  [[ "$digest" == "$real_codex_integrity" ]] ||
    fail "$url downloaded with the integrity $digest, not the $real_codex_integrity the repository holds for it"
  tar xzf "$archive" -C "$release" || fail "could not unpack $archive"
  real_codex_bin=$release/package/vendor/$triple/bin/codex
  [[ -x "$real_codex_bin" ]] || fail "the Codex release holds no executable vendor/$triple/bin/codex"
  real_codex_reported=$(isolated_exec "" HOME="$release/home" CODEX_HOME="$release/codex-home" TMPDIR="$release/tmp" -- \
    "$real_codex_bin" --version 2>>"$work/logs/codex-release.log") ||
    fail "could not run $real_codex_bin; see $work/logs/codex-release.log"
  [[ "$real_codex_reported" == "codex-cli $real_codex_version" ]] ||
    fail "$real_codex_bin reports '$real_codex_reported', not codex-cli $real_codex_version"
}

# real_codex_build_plugin TREE DIR: codex-envoy built from TREE as release.yaml's
# claude_envoy_build builds it (scripts/build.ts --codex-out) and packed with `bun pm pack`,
# unpacked into DIR/plugin.
real_codex_build_plugin() {
  local source_tree=$1 dir=$2 tarballs
  rm -rf -- "$dir"
  mkdir -p "$dir/pack" "$dir/plugin"
  (cd "$source_tree/packages/claude-envoy" && bun scripts/build.ts --codex-out "$dir/build") >"$dir/build.log" 2>&1 ||
    fail "codex-envoy did not build from $source_tree; see $dir/build.log"
  (cd "$dir/build" && bun pm pack --destination "$dir/pack") >"$dir/pack.log" 2>&1 ||
    fail "codex-envoy did not pack from $source_tree; see $dir/pack.log"
  tarballs=("$dir"/pack/*.tgz)
  [[ ${#tarballs[@]} -eq 1 && -f "${tarballs[0]}" ]] ||
    fail "packing codex-envoy from $source_tree left no one tarball in $dir/pack"
  tar xzf "${tarballs[0]}" -C "$dir/plugin" --strip-components=1 || fail "could not unpack ${tarballs[0]}"
  [[ -r "$dir/plugin/.codex-plugin/plugin.json" && -r "$dir/plugin/dist/envoy-channel.js" ]] ||
    fail "the codex-envoy packed from $source_tree holds no .codex-plugin/plugin.json and dist/envoy-channel.js"
}

# real_codex_build_stages: every codex-envoy the thread runs, in the order it runs them, each built
# before anything starts, since a build between two plugins would hold Codex down for minutes:
# one for each revision --codex-plugins-from names (`git archive <rev> | tar -x`, as --plugins-from
# extracts its tree), and last the plugins tree's; each with the commit it is built from.
real_codex_build_stages() {
  local rev full source_tree dir i=0
  local -a revs=()
  [[ -z "$codex_plugins_from" ]] || IFS=, read -r -a revs <<<"$codex_plugins_from"
  for rev in "${revs[@]}"; do
    full=$(git -C "$repo_root" rev-parse --verify --quiet "${rev}^{commit}") ||
      refuse "--codex-plugins-from $rev names no commit git can read"
    source_tree=$work/codex-tree-$i-${full:0:12}
    mkdir -p "$source_tree"
    git -C "$repo_root" archive "$full" | tar -x -C "$source_tree" || fail "git archive $full | tar -x failed"
    (cd "$source_tree" && bun install --frozen-lockfile --ignore-scripts) >"$work/logs/bun-install-codex-$i.log" 2>&1 ||
      fail "bun install in $source_tree failed; see $work/logs/bun-install-codex-$i.log"
    dir=$work/codex-plugins/$i
    real_codex_build_plugin "$source_tree" "$dir"
    real_codex_stage_dir+=("$dir")
    real_codex_stage_label+=("$full (git archive into $source_tree)")
    real_codex_stage_commit+=("$full")
    i=$((i + 1))
  done
  dir=$work/codex-plugins/$i
  real_codex_build_plugin "$plugins_tree" "$dir"
  real_codex_stage_dir+=("$dir")
  real_codex_stage_label+=("$plugins_label")
  real_codex_stage_commit+=("$(real_codex_tree_commit)")
}

# real_codex_tree_commit: the commit of the plugins tree: the revision --plugins-from or
# --build-from extracted it from, which its label names first, or this checkout's HEAD, which the
# working copy may change; `unknown` where git reads neither.
real_codex_tree_commit() {
  local rev=${plugins_label%% *}
  if [[ "$plugins_tree" == "$repo_root" ]]; then
    git -C "$repo_root" rev-parse --verify --quiet HEAD 2>/dev/null || echo unknown
  elif [[ "$rev" =~ ^[0-9a-f]{40,64}$ ]]; then
    printf '%s\n' "$rev"
  else
    echo unknown
  fi
}

# real_codex_run ARGS...: Codex with the session's home, Codex home and TMPDIR, and none of its
# other settings: a command that reads or changes the installation and starts no thread, so it gets
# no model key.
real_codex_run() {
  (cd "$real_codex_cwd" && isolated_exec "" HOME="$real_codex_base/home" CODEX_HOME="$real_codex_home" \
    TMPDIR="$real_codex_base/tmp" -- timeout 60 "$real_codex_bin" "$@")
}

# real_codex_prepare: the session's directories under the evidence directory, Codex's config.toml,
# the envoy.json its ENVOY_CONFIG_FILE names and the run's marketplace, added to Codex. TMPDIR is a
# directory beside the Codex home, never above it: Codex refuses to make its helper binaries in a
# Codex home under its TMPDIR. The config names the model provider and the policies alone, so Codex
# keeps its default tools and features: the provider is the model gateway's Responses API, whose key
# Codex reads from the variable env_key names, which Codex alone is given; approval_policy never and
# the danger-full-access sandbox let a turn run its tools with no one to ask; and the working
# directory is trusted, so Codex asks nothing at its start. The marketplace is this checkout's
# (.agents/plugins/marketplace.json) with codex-envoy's npm source swapped for a local directory
# that each stage's build replaces, so every stage installs under one marketplace name and keeps one
# state directory.
real_codex_prepare() {
  local marketplace=$repo_root/.agents/plugins/marketplace.json
  real_codex_base=$work/sessions/codex
  real_codex_home=$real_codex_base/codex-home
  real_codex_cwd=$real_codex_base/cwd
  real_codex_market=$work/codex-market
  real_codex_log=$work/logs/codex.log
  real_codex_socket=$real_codex_socket_dir/codex
  # shellcheck disable=SC2034 # the caller's array, keyed by session label
  home[codex]=$real_codex_base
  mkdir -p "$real_codex_home" "$real_codex_cwd" "$real_codex_base/home" "$real_codex_base/tmp" \
    "$real_codex_market/.agents/plugins" "$real_codex_home/app-server-daemon"
  # The app-server daemon the terminal starts replaces itself with the newest production release
  # five minutes after it starts, and again at each interval, unless its own settings say no
  # (codex-rs/app-server-daemon/src/settings.rs, `updater.autoUpdateEnabled`, and update_loop.rs's
  # INITIAL_UPDATE_DELAY, at rust-v0.171.0): that leaves the thread on a release the run did not pin
  # and drops the plugin's server for it.
  printf '{"updater":{"autoUpdateEnabled":false}}\n' >"$real_codex_home/app-server-daemon/settings.json"
  # The [notice] and [tui] tables are what Codex 0.171.0 writes itself when a person answers "Use
  # existing model" to its "Meet GPT-6 Sol" prompt for gpt-5.5, which otherwise holds the first
  # prompt behind it for good; another SESSION_DELIVERY_CODEX_MODEL can get a prompt of its own,
  # which the run's wait then shows on Codex's terminal.
  jq -rn --arg model "$real_codex_model" --arg url "$real_codex_base_url" --arg cwd "$real_codex_cwd" '
    "model = \($model | tojson)",
    "model_provider = \"gateway\"",
    "approval_policy = \"never\"",
    "sandbox_mode = \"danger-full-access\"",
    "check_for_update_on_startup = false",
    "[analytics]",
    "enabled = false",
    "[model_providers.gateway]",
    "name = \"gateway\"",
    "base_url = \($url | tojson)",
    "wire_api = \"responses\"",
    "env_key = \"SESSION_DELIVERY_CODEX_MODEL_KEY\"",
    "requires_openai_auth = false",
    "[projects.\($cwd | tojson)]",
    "trust_level = \"trusted\"",
    "[tui.model_availability_nux]",
    "\"gpt-6.1-sol\" = 1",
    "[notice.model_migrations]",
    "\"gpt-5.5\" = \"gpt-6-sol\""' >"$real_codex_home/config.toml"
  jq -n --arg url "$(listener_url shared)" --arg nats "$nats_url" --arg server "$dispatch_url" --arg token "$agent_token" \
    '{envoy: {enabled: true, url: $url, natsUrls: [$nats]}, dispatch: {enabled: true, serverUrl: $server, token: $token}}' \
    >"$real_codex_base/envoy.json"
  chmod 600 "$real_codex_base/envoy.json"
  jq -e 'any(.plugins[]?; .name == "codex-envoy")' "$marketplace" >/dev/null || fail "$marketplace names no codex-envoy plugin"
  jq '.plugins |= map(if .name == "codex-envoy" then .source = {source: "local", path: "./plugins/codex-envoy"} else . end)' \
    "$marketplace" >"$real_codex_market/.agents/plugins/marketplace.json"
  real_codex_market_name=$(jq -r .name "$marketplace")
  real_codex_state=$real_codex_home/plugins/data/codex-envoy-$real_codex_market_name
  real_codex_run plugin marketplace add "$real_codex_market" >>"$real_codex_log" 2>&1 ||
    fail "codex plugin marketplace add failed; see $real_codex_log"
}

# The hook trust a person gives in Codex's terminal, written through Codex's own app server: every
# command hook of the installed codex-envoy (`hooks/list`) gets its current hash as its trusted one
# (`config/batchWrite`), and Codex must then list each of them trusted. A plugin's hashes cover its
# hook commands and its content, so each stage's install is trusted again.
readonly real_codex_trust_js='
const { CODEX_BIN, CODEX_TRUST_CWD, CODEX_TRUST_PLUGIN, CODEX_TRUST_EXPECTED } = process.env;
const child = Bun.spawn([CODEX_BIN, "app-server", "--stdio"], { stdin: "pipe", stdout: "pipe", stderr: "inherit" });
const waiting = new Map();
let sequence = 0;
(async () => {
  let pending = "";
  const decoder = new TextDecoder();
  for await (const chunk of child.stdout) {
    pending += decoder.decode(chunk, { stream: true });
    for (let end; (end = pending.indexOf("\n")) >= 0;) {
      const line = pending.slice(0, end);
      pending = pending.slice(end + 1);
      if (!line.trim()) continue;
      const message = JSON.parse(line);
      if (message.id !== undefined && waiting.has(message.id)) {
        waiting.get(message.id)(message);
        waiting.delete(message.id);
      }
    }
  }
})();
const call = (method, params) => {
  const id = ++sequence;
  child.stdin.write(JSON.stringify({ method, params, id }) + "\n");
  child.stdin.flush();
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error(method + " got no answer in 60 s")), 60000);
    waiting.set(id, (message) => {
      clearTimeout(timer);
      if (message.error !== undefined) reject(new Error(method + " refused: " + JSON.stringify(message.error)));
      else resolve(message.result);
    });
  });
};
const pluginHooks = async () =>
  ((await call("hooks/list", { cwds: [CODEX_TRUST_CWD] })).data ?? [])
    .flatMap((entry) => entry.hooks ?? [])
    .filter((hook) => hook.pluginId === CODEX_TRUST_PLUGIN);
try {
  await call("initialize", { clientInfo: { name: "envoy_session_delivery", version: "1" }, capabilities: { experimentalApi: true } });
  child.stdin.write(JSON.stringify({ method: "initialized", params: {} }) + "\n");
  const declared = await pluginHooks();
  if (String(declared.length) !== CODEX_TRUST_EXPECTED || declared.some((hook) => !hook.key || !hook.currentHash))
    throw new Error("Codex lists " + declared.length + " hooks of " + CODEX_TRUST_PLUGIN + " of the " + CODEX_TRUST_EXPECTED + " its hooks.json declares, not each with a key and a hash");
  await call("config/batchWrite", {
    edits: declared.map((hook) => ({
      keyPath: "hooks.state." + JSON.stringify(hook.key) + ".trusted_hash",
      value: hook.currentHash,
      mergeStrategy: "upsert",
    })),
  });
  const trusted = (await pluginHooks()).filter((hook) => hook.trustStatus === "trusted");
  if (trusted.length !== declared.length)
    throw new Error("Codex lists " + trusted.length + " of the " + declared.length + " hooks of " + CODEX_TRUST_PLUGIN + " trusted after the write");
  console.log(trusted.length);
} finally {
  child.kill();
}
'

# real_codex_install STAGE: the codex-envoy that stage built, installed and trusted
# (real_codex_add), and which build is installed then recorded (real_codex_record_installed),
# whether the install passed or failed. Returns 1 with real_codex_problem set when either fails.
real_codex_install() {
  local problem=""
  real_codex_add "$1" || problem=$real_codex_problem
  real_codex_record_installed "$1" "$problem" || return 1
  [[ -z "$problem" ]]
}

# real_codex_holds_build BUILD COPY: whether COPY holds every file of the plugin directory BUILD at
# the same path, byte for byte, as a copy `codex plugin add` installed of that build does.
real_codex_holds_build() {
  local build=$1 copy=$2 file
  [[ -d "$build" && -d "$copy" ]] || return 1
  while IFS= read -r -d '' file; do
    cmp -s -- "$build/$file" "$copy/$file" || return 1
  done < <(cd "$build" && find . ! -type d -print0)
}

# real_codex_record_installed STAGE PROBLEM: <evidence>/codex-plugins.json, which the step-6 driver
# (lib/live-conversation-codex-stage-install.ts) reads after each move: each stage's commit and label;
# `installed`, the commit of the stage whose build the installed copy holds whole
# (real_codex_holds_build), STAGE's first since two stages can build alike, or "" where it is no
# stage's build; and `problem`, PROBLEM, why STAGE's install failed, or "". A copy left from an
# install before a failed one is that earlier stage's, so the record names the plugin the thread
# then runs.
real_codex_record_installed() {
  local stage=$1 problem=$2 installed="" i record=$work/codex-plugins.json
  local -a order=("$1") stages=()
  for i in "${!real_codex_stage_dir[@]}"; do
    ((i == stage)) || order+=("$i")
    stages+=("${real_codex_stage_commit[$i]}" "${real_codex_stage_label[$i]}")
  done
  for i in "${order[@]}"; do
    if real_codex_holds_build "${real_codex_stage_dir[$i]}/plugin" "${real_codex_installed:-}"; then
      installed=${real_codex_stage_commit[$i]}
      break
    fi
  done
  if ! jq -n --arg installed "$installed" --arg problem "$problem" \
    '$ARGS.positional as $s | {installed: $installed, problem: $problem, stages: [range(0; $s | length; 2) | {commit: $s[.], label: $s[. + 1]}]}' \
    --args "${stages[@]}" >"$record.new"; then
    real_codex_problem="could not write $record"
    return 1
  fi
  mv -f -- "$record.new" "$record"
}

# real_codex_add STAGE: the codex-envoy that stage built, put into the marketplace's plugin
# directory and installed with `codex plugin add`, which copies it into the Codex home's plugin
# cache and leaves the plugin's state directory as it is; the installed copy must hold every file
# of that build (real_codex_holds_build), and its hooks are trusted. Returns 1 with
# real_codex_problem set when one of those fails.
real_codex_add() {
  local stage=$1 plugin=${real_codex_stage_dir[$1]}/plugin expected trusted
  rm -rf -- "$real_codex_market/plugins/codex-envoy"
  mkdir -p "$real_codex_market/plugins"
  cp -R -- "$plugin" "$real_codex_market/plugins/codex-envoy"
  if ! real_codex_run plugin add "codex-envoy@$real_codex_market_name" >>"$real_codex_log" 2>&1; then
    real_codex_problem="codex plugin add failed for codex-envoy from ${real_codex_stage_label[$stage]}; see $real_codex_log"
    return 1
  fi
  real_codex_installed=$real_codex_home/plugins/cache/$real_codex_market_name/codex-envoy/$(jq -r .version "$plugin/.codex-plugin/plugin.json")
  if ! real_codex_holds_build "$plugin" "$real_codex_installed"; then
    real_codex_problem="codex plugin add installed no copy of codex-envoy from ${real_codex_stage_label[$stage]} at $real_codex_installed; see $real_codex_log"
    return 1
  fi
  if ! expected=$(jq '[.hooks[]?[]?.hooks[]? | select(.type == "command")] | length' "$real_codex_installed/hooks/hooks.json"); then
    real_codex_problem="could not read the command hooks of $real_codex_installed/hooks/hooks.json"
    return 1
  fi
  if ! trusted=$(cd "$real_codex_cwd" && isolated_exec "" HOME="$real_codex_base/home" CODEX_HOME="$real_codex_home" \
    TMPDIR="$real_codex_base/tmp" CODEX_BIN="$real_codex_bin" CODEX_TRUST_CWD="$real_codex_cwd" \
    CODEX_TRUST_PLUGIN="codex-envoy@$real_codex_market_name" CODEX_TRUST_EXPECTED="$expected" -- \
    timeout 120 bun -e "$real_codex_trust_js" 2>>"$real_codex_log"); then
    real_codex_problem="Codex did not trust the hooks of codex-envoy from ${real_codex_stage_label[$stage]}; see $real_codex_log"
    return 1
  fi
  real_codex_stage=$stage
  note "codex-envoy $(jq -r .version "$real_codex_installed/.codex-plugin/plugin.json") from ${real_codex_stage_label[$stage]} installed at $real_codex_installed, its $trusted command hooks trusted"
}

real_codex_tmux() { "$real_codex_tmux_bin" -S "$real_codex_socket" "$@"; }
# real_codex_alive: Codex still runs in its pane (the pane stays when it exits: remain-on-exit).
real_codex_alive() { [[ "$(real_codex_tmux list-panes -t codex -F '#{pane_dead}' 2>/dev/null)" == 0 ]]; }
# real_codex_screen: the last lines Codex's terminal shows, on one line, for a note.
real_codex_screen() { { real_codex_tmux capture-pane -p -t codex 2>/dev/null || true; } | tail -n 15 | tr -s '\n' ' '; }
# real_codex_record: the record the plugin's SessionStart hook wrote for the thread, kept either as
# codex-sessions/<codex pid>.json or as codex-sessions/<codex pid>/<thread>.json
# (packages/claude-envoy/src/codex/codex-session-record.ts); it prints the first one's path.
real_codex_record() {
  local found
  found=$(compgen -G "$real_codex_state/codex-sessions/*.json" || compgen -G "$real_codex_state/codex-sessions/*/*.json") ||
    return 1
  printf '%s\n' "$found" | head -n 1
}

# real_codex_wait SECONDS WHAT COMMAND...: waits for COMMAND to succeed, and returns 1 with
# real_codex_problem set when Codex exits first or SECONDS pass.
real_codex_wait() {
  local limit=$1 what=$2 deadline=$((SECONDS + $1))
  shift 2
  while ((SECONDS < deadline)); do
    if "$@" >/dev/null 2>&1; then return 0; fi
    if ! real_codex_alive; then
      real_codex_problem="Codex exited while the run waited for $what; its terminal: $(real_codex_screen)"
      return 1
    fi
    sleep 0.5
  done
  "$@" >/dev/null 2>&1 && return 0
  real_codex_problem="timed out after ${limit}s waiting for $what; Codex's terminal: $(real_codex_screen)"
  return 1
}

# real_codex_start fresh|resume: Codex's terminal in a tmux server of its own, as a person runs
# `codex` (fresh, with the first prompt as its argument) or `codex resume <thread>` (resume). Codex
# gets the model key in the variable its provider's env_key names, and ENVOY_CONFIG_FILE, which the
# plugin's manifest hands its MCP server; tmux's server and the processes under it hold the key in
# their environment, never in an argument or a file.
real_codex_start() {
  local -a codex_argv=("$real_codex_bin" "$real_codex_first_prompt")
  [[ "$1" != resume ]] || codex_argv=("$real_codex_bin" resume "${sid[codex]}")
  printf 'set -g remain-on-exit on\nset -g history-limit 50000\n' >"$real_codex_base/tmux.conf"
  real_codex_launches=$((real_codex_launches + 1))
  if ! (cd "$real_codex_cwd" && isolated_exec "" HOME="$real_codex_base/home" CODEX_HOME="$real_codex_home" \
    TMPDIR="$real_codex_base/tmp" TERM=xterm-256color LANG=C.UTF-8 ENVOY_CONFIG_FILE="$real_codex_base/envoy.json" \
    ENVOY_HEARTBEAT_MS="$heartbeat_ms" SESSION_DELIVERY_CODEX_MODEL_KEY="$real_codex_key" -- \
    "$real_codex_tmux_bin" -S "$real_codex_socket" -f "$real_codex_base/tmux.conf" new-session -d -s codex -x 200 -y 50 \
    -c "$real_codex_cwd" "${codex_argv[@]}") >>"$work/logs/codex-tmux.log" 2>&1; then
    real_codex_problem="tmux did not start Codex; see $work/logs/codex-tmux.log"
    return 1
  fi
  real_codex_running=1
}

# real_codex_session: the Codex session up for the serve banner: prepared, the first stage
# installed, Codex started with its first prompt, the thread's id and rollout read from the record
# the plugin's SessionStart hook writes, and the thread registered at listener `shared`.
real_codex_session() {
  local record
  real_codex_prepare
  real_codex_install 0 || fail "$real_codex_problem"
  real_codex_start fresh || fail "$real_codex_problem"
  real_codex_wait 180 "the plugin's SessionStart record of Codex's first prompt" real_codex_record ||
    fail "$real_codex_problem"
  record=$(real_codex_record)
  sid[codex]=$(jq -r '.session_id // empty' "$record")
  [[ -n "${sid[codex]}" ]] || fail "the plugin's SessionStart record $record names no session_id"
  add_transcript codex "$(jq -r .transcript_path "$record")"
  real_codex_wait 120 "listener shared to register thread ${sid[codex]}" registered shared "${sid[codex]}" ||
    fail "$real_codex_problem"
  note "Codex ($real_codex_reported) thread ${sid[codex]} in tmux $real_codex_socket, codex-envoy from ${real_codex_stage_label[0]}; rollout ${transcript[codex]}"
}

# real_codex_processes: the pid of every process this user may read that carries the session's
# Codex home in its environment: Codex's terminal, the app server it runs the thread in, the
# plugin's hooks and MCP server, and anything those start.
real_codex_processes() {
  { grep -lsxzF -- "CODEX_HOME=$real_codex_home" /proc/[0-9]*/environ || true; } | sed 's|^/proc/\([0-9]*\)/environ$|\1|'
}

# real_codex_stop: Codex stopped as a person quits it, two ^Cs, which close the plugin's MCP
# server's stdin, so the server deregisters the thread; its terminal kept as terminal-<launch>.txt;
# its tmux server and Codex's app server daemon stopped; and, after 15 s, every process still
# carrying the Codex home SIGKILLed, so the next start loads its plugin afresh.
real_codex_stop() {
  local i p
  if real_codex_tmux has-session -t codex 2>/dev/null; then
    if real_codex_alive; then
      real_codex_tmux send-keys -t codex C-c 2>/dev/null || true
      sleep 0.5
      real_codex_tmux send-keys -t codex C-c 2>/dev/null || true
      for ((i = 0; i < 30; i++)); do real_codex_alive || break; sleep 0.5; done
    fi
    real_codex_tmux capture-pane -p -S - -t codex >"$real_codex_base/terminal-$real_codex_launches.txt" 2>/dev/null || true
    real_codex_tmux kill-server 2>/dev/null || true
  fi
  real_codex_run app-server daemon stop >>"$real_codex_log" 2>&1 || true
  for ((i = 0; i < 30; i++)); do [[ -n "$(real_codex_processes)" ]] || break; sleep 0.5; done
  for p in $(real_codex_processes); do kill -KILL "$p" 2>/dev/null || true; done
  real_codex_running=""
}

# real_codex_next_plugin: `touch <evidence>/codex-next`. Codex stopped, and the next stage's
# codex-envoy installed into the same Codex home and trusted, with the plugin's state directory left
# as it is; Codex stays stopped until real_codex_resume, so the state directory can be changed
# between two plugins.
real_codex_next_plugin() {
  local next=$((real_codex_stage + 1))
  if [[ -z "$real_codex_running" ]]; then
    note "Codex is stopped on codex-envoy from ${real_codex_stage_label[$real_codex_stage]}: touch $work/codex-resume first"
    return 0
  fi
  if ((next >= ${#real_codex_stage_dir[@]})); then
    note "Codex runs the last plugin, codex-envoy from ${real_codex_stage_label[$real_codex_stage]}: there is no next one"
    return 0
  fi
  note "stopping Codex (thread ${sid[codex]}) to move it to codex-envoy from ${real_codex_stage_label[$next]}"
  real_codex_previous_instance=$(instance_id codex) || real_codex_previous_instance=""
  real_codex_stop
  if real_codex_install "$next"; then
    note "Codex stopped on codex-envoy from ${real_codex_stage_label[$next]}, the state directory $real_codex_state kept: touch $work/codex-resume to resume thread ${sid[codex]}"
  else
    note "Codex stopped; $real_codex_problem"
  fi
}

# real_codex_resume: `touch <evidence>/codex-resume`. `codex resume <thread>` on the installed
# plugin, in the same Codex home, then up to 90 s for the plugin to register the thread again; it
# may wait for the thread's next prompt, at which Codex runs the plugin's SessionStart hook.
real_codex_resume() {
  if [[ -n "$real_codex_running" ]]; then
    note "Codex already runs thread ${sid[codex]}: there is nothing to resume"
    return 0
  fi
  if ! real_codex_start resume; then
    note "Codex did not resume: $real_codex_problem"
    return 0
  fi
  if real_codex_wait 90 "the plugin to register thread ${sid[codex]} again" instance_id codex "$real_codex_previous_instance"; then
    note "Codex restart complete: thread ${sid[codex]} resumed on codex-envoy from ${real_codex_stage_label[$real_codex_stage]} and registered again"
  elif real_codex_alive; then
    note "Codex restart complete: thread ${sid[codex]} resumed on codex-envoy from ${real_codex_stage_label[$real_codex_stage]}, not registered again yet: the plugin's SessionStart hook registers it at the thread's next prompt; Codex's terminal: $(real_codex_screen)"
  else
    real_codex_running=""
    note "Codex did not resume: $real_codex_problem"
  fi
}

# real_codex_banner: the serve banner's lines for the Codex session. Each command is one a person
# runs as printed, with <words> replaced.
real_codex_banner() {
  local i state q="'" card tmux_at="$real_codex_tmux_bin -S $real_codex_socket"
  card=$(jq -cn --arg s "${sid[codex]}" '{target_session: $s, source: "agent", source_session: "live-delivery-tester", message: "<words>"}')
  printf '  CODEX_HOME         %s\n' "$real_codex_home"
  printf '  plugin state       %s\n' "$real_codex_state"
  printf '  Codex              %s (@openai/codex@%s-%s, %s), %s\n' "$real_codex_reported" "$real_codex_version" \
    "$real_codex_platform" "$real_codex_integrity" "$real_codex_bin"
  printf '                     on %s through the model gateway at %s (Responses API), with its default\n' \
    "$real_codex_model" "$real_codex_base_url"
  printf '                     tools and features (no [features] or [tools] setting), approval_policy never\n'
  printf '                     and sandbox_mode danger-full-access\n'
  for i in "${!real_codex_stage_label[@]}"; do
    state=""
    ((i != real_codex_stage)) || state=" (installed now)"
    printf '  codex-envoy %-6s %s%s\n' "$((i + 1))." "${real_codex_stage_label[$i]}" "$state"
  done
  printf '  its terminal       %s attach -t codex   (detach with C-b d)\n' "$tmux_at"
  printf '  type a prompt      %s send-keys -t codex -l %s<words>%s && %s send-keys -t codex Enter\n' "$tmux_at" "$q" "$q" "$tmux_at"
  printf '  codex queue        env HOME=%s CODEX_HOME=%s TMPDIR=%s %s queue --thread %s --message=%s<words>%s\n' \
    "$real_codex_base/home" "$real_codex_home" "$real_codex_base/tmp" "$real_codex_bin" "${sid[codex]}" "$q" "$q"
  printf '  an agent%ss card     curl -sS -X POST -H %sContent-Type: application/json%s -d %s%s%s %s/v1/messages/send\n' \
    "$q" "$q" "$q" "$q" "$card" "$q" "$(listener_url shared)"
  if ((${#real_codex_stage_dir[@]} > 1)); then
    printf 'next Codex plugin    touch %s: stops Codex and installs the next codex-envoy into the\n' "$work/codex-next"
    printf '                     same CODEX_HOME, keeping the plugin state, and leaves Codex stopped\n'
    printf 'resume Codex         touch %s: codex resume %s on the installed plugin,\n' "$work/codex-resume" "${sid[codex]}"
    printf '                     done at the note Codex restart complete:\n'
  fi
}
