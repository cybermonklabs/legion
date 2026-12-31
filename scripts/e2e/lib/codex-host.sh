# shellcheck shell=bash disable=SC2154 # the variables named below are the caller's to set

declare -A codex_transcript=()
declare -A codex_model_answered=()

codex_build_market() {
  local market_tree=$1 marketplace=$1/.agents/plugins/marketplace.json tarballs
  local -a dist=()
  [ -z "${2:-}" ] || dist=(--dist "$2")
  jq -e 'any(.plugins[]?; .name == "codex-envoy")' "$marketplace" >/dev/null ||
    fail "$marketplace names no codex-envoy plugin"
  mkdir -p "$work/codex-pack" "$work/codex-market/.agents/plugins" "$work/codex-market/plugins/codex-envoy"
  (cd "$market_tree/packages/claude-envoy" && bun scripts/build.ts --codex-out "$work/codex-envoy" "${dist[@]}") \
    >"$work/logs/build-codex-envoy.log" 2>&1 || fail "codex-envoy did not build; see $work/logs/build-codex-envoy.log"
  (cd "$work/codex-envoy" && bun pm pack --destination "$work/codex-pack") >"$work/logs/pack-codex-envoy.log" 2>&1 ||
    fail "codex-envoy did not pack; see $work/logs/pack-codex-envoy.log"
  tarballs=("$work"/codex-pack/*.tgz)
  { [ "${#tarballs[@]}" = 1 ] && [ -f "${tarballs[0]}" ]; } ||
    fail "packing codex-envoy left no one tarball in $work/codex-pack"
  codex_plugin=$work/codex-market/plugins/codex-envoy
  tar xzf "${tarballs[0]}" -C "$codex_plugin" --strip-components=1
  codex_manifest=$codex_plugin/.codex-plugin/plugin.json
  { [ -r "$codex_manifest" ] && [ -r "$codex_plugin/dist/envoy-channel.js" ]; } ||
    fail "the packed codex-envoy holds no .codex-plugin/plugin.json and dist/envoy-channel.js"
  codex_market_name=$(jq -r .name "$marketplace")
  jq '.plugins |= map(if .name == "codex-envoy" then .source = {source: "local", path: "./plugins/codex-envoy"} else . end)' \
    "$marketplace" >"$work/codex-market/.agents/plugins/marketplace.json"
  codex_plugin_version=$(jq -r .version "$codex_manifest")
}

codex_pack() {
  local drop
  codex_build_market "$root"
  for drop in "${manifest_drops[@]}"; do
    jq --arg v "$drop" '.mcpServers.envoy.env_vars -= [$v]' "$codex_manifest" >"$work/codex-manifest.json"
    mv "$work/codex-manifest.json" "$codex_manifest"
  done
  if jq -e '.mcpServers.envoy.env_vars | index("NATS_AUTH")' "$codex_manifest" >/dev/null; then
    codex_names_nats_auth=true
  else
    codex_names_nats_auth=false
  fi
  echo "   codex-envoy $codex_plugin_version packed; its manifest names NATS_AUTH among env_vars: $codex_names_nats_auth"
  [ "$hosts" = plugins ] || return 0
  jq '.mcpServers.envoy.env_vars += ["BUN_OPTIONS"]' \
    "$codex_manifest" >"$work/codex-manifest.json"
  mv "$work/codex-manifest.json" "$codex_manifest"
  (cd "$root" && bun build --compile "$drivers/codex-client.ts" --outfile "$work/codex-bin/codex") \
    >"$work/logs/build-codex-client.log" 2>&1 ||
    refuse "the stand-in codex did not build; see $work/logs/build-codex-client.log"
}

codex_envoy() {
  told "$1"
  dialled "$1"
  mkdir -p "$2/.config/legion"
  jq -n --arg url "$ENVOY_URL" --arg nats "$dial_url" --argjson named "$told_file" \
    '{envoy: ({enabled: true, url: $url, natsUrls: [$nats]} + (if $named then {natsAuth: "broker"} else {} end)),
      dispatch: {enabled: false}}' >"$2/.config/legion/envoy.json"
}

codex_start() {
  if [ "$hosts" = plugins ]; then codex_start_standins; else codex_start_real; fi
}

codex_start_standins() {
  local label base installed flags
  for label in "${codex_labels[@]}"; do
    base=$work/$label
    installed=$base/codex-home/plugins/cache/$codex_market_name/codex-envoy/$codex_plugin_version
    mkdir -p "$installed" "$base/home" "$base/cwd"
    cp -R "$codex_plugin/." "$installed/"
    codex_envoy "$label" "$base/home"
    flags=()
    ! withholds "$label" || flags=(--withhold-queue-answers true)
    client_fifo "$label"
    (close_held_fifos && cd -- "$base/cwd" &&
      exec env -i PATH="$PATH" HOME="$base/home" TMPDIR="$scratch" CODEX_HOME="$base/codex-home" \
        ENVOY_HEARTBEAT_MS="$heartbeat_ms" "${broker_env[@]}" "${dial_env[@]}" "${told_env[@]}" \
        "$work/codex-bin/codex" --plugin "$installed" --cwd "$base/cwd" \
        --stderr "$work/logs/$label-server.err" --hook-log "$base/hooks.jsonl" "${flags[@]}") \
      <"$work/$label.stdin" >"${client_out[$label]}" 2>"$work/logs/$label.err" &
    scenario_pids+=($!)
  done
  for label in "${codex_labels[@]}"; do
    wait_for 120 client_ready "$label" ||
      refuse "the $label Codex client did not start: $(tail -n 10 "$work/logs/$label.err") $(tail -n 10 "$work/logs/$label-server.err" 2>/dev/null)"
    codex_keep_server_env "$label"
    send "$label" "$(jq -cn --arg s "${codex_session[$label]}" '{op: "start", session: $s}')"
  done
}

codex_start_real() {
  local label base sock record codex_cache
  tmux_bin=$host_bin/tmux
  codex_cache=${XDG_CACHE_HOME:-$HOME/.cache}
  mkdir -p "$codex_cache"
  codex_root=$(mktemp -d "$codex_cache/ncs-codex.XXXXXX")
  case $codex_root/ in
    "${TMPDIR:-/tmp}"/* | /tmp/*)
      refuse "the Codex homes would be under $codex_root, a temporary directory, where Codex refuses its helper binaries: set XDG_CACHE_HOME to a directory outside it"
      ;;
  esac
  codex_tmux_dir=$(mktemp -d /tmp/ncs-codex-tmux.XXXXXX)
  for label in "${codex_labels[@]}"; do
    base=$codex_root/$label
    mkdir -p "$base/codex-home" "$base/home" "$base/cwd" "$base/tmp"
    codex_envoy "$label" "$base/home"
    codex_config "$base/codex-home" "$base/cwd" ncs NCS_CODEX_MODEL_KEY
    codex_install_plugin "$label" "$base/codex-home" "$base/home" "$base/tmp" "$work/logs/$label-install.log"
    sock=$codex_tmux_dir/$label
    (isolated PATH="$PATH" HOME="$base/home" CODEX_HOME="$base/codex-home" TMPDIR="$base/tmp" \
      TERM=xterm-256color LANG=C.UTF-8 NCS_CODEX_MODEL_KEY="$(<"$work/codex-model-key")" \
      ENVOY_HEARTBEAT_MS="$heartbeat_ms" "${broker_env[@]}" "${dial_env[@]}" "${told_env[@]}" -- \
      "$tmux_bin" -S "$sock" -f /dev/null new-session -d -s codex -x 200 -y 50 -c "$base/cwd" \
      "$codex_bin" --dangerously-bypass-hook-trust) >>"$work/logs/$label-tmux.log" 2>&1 ||
      refuse "tmux did not start Codex for $label; see $work/logs/$label-tmux.log"
    codex_tmux_sockets+=("$sock")
  done
  for label in "${codex_labels[@]}"; do
    sock=$codex_tmux_dir/$label
    wait_for 120 codex_ready "$sock" ||
      refuse "Codex showed no prompt for $label: $(codex_pane_tail "$sock")"
    codex_keep_server_env "$label"
    codex_first_prompt "$sock"
  done
  for label in "${codex_labels[@]}"; do
    wait_for 120 codex_record "$label" >/dev/null ||
      refuse "Codex's SessionStart hook recorded no session for $label: $(codex_pane_tail "$codex_tmux_dir/$label")"
    record=$(codex_record "$label" | head -n 1)
    # shellcheck disable=SC2004 # codex_session is the script's associative array, keyed by label
    codex_session[$label]=$(jq -r '.session_id' "$record")
    codex_transcript[$label]=$(jq -r '.transcript_path' "$record")
    transcripts+=("${codex_transcript[$label]}")
    register_session "${codex_session[$label]}"
    note "Codex session ($label) ${codex_session[$label]}"
  done
}

codex_config() {
  jq -rn --arg model "$codex_model" --arg url "$codex_base_url" --arg cwd "$2" --arg provider "$3" --arg env_key "$4" '
    "model = \($model | tojson)",
    "model_provider = \($provider | tojson)",
    "approval_policy = \"never\"",
    "sandbox_mode = \"read-only\"",
    "[model_providers.\($provider)]",
    "name = \($provider | tojson)",
    "base_url = \($url | tojson)",
    "wire_api = \"responses\"",
    "env_key = \($env_key | tojson)",
    "requires_openai_auth = false",
    "[projects.\($cwd | tojson)]",
    "trust_level = \"trusted\""' >"$1/config.toml"
}

codex_install_plugin() {
  local installed=$2/plugins/cache/$codex_market_name/codex-envoy/$codex_plugin_version
  (env -i PATH="$PATH" HOME="$3" CODEX_HOME="$2" TMPDIR="$4" "$codex_bin" plugin marketplace add "$work/codex-market") \
    >>"$5" 2>&1 || fail "codex plugin marketplace add failed for $1; see $5"
  (env -i PATH="$PATH" HOME="$3" CODEX_HOME="$2" TMPDIR="$4" "$codex_bin" plugin add "codex-envoy@$codex_market_name") \
    >>"$5" 2>&1 || fail "codex plugin add failed for $1; see $5"
  cmp -s "$codex_manifest" "$installed/.codex-plugin/plugin.json" ||
    fail "codex plugin add installed no copy of the packed manifest at $installed; see $5"
}

codex_composer() {
  local pane
  pane=$("$tmux_bin" -S "$1" capture-pane -p -t codex 2>/dev/null) || return 1
  grep -q 'Ask Codex' <<<"$pane" && ! grep -qE 'model: +loading' <<<"$pane"
}

codex_ready() {
  local pane
  pane=$("$tmux_bin" -S "$1" capture-pane -p -t codex 2>/dev/null) || return 1
  if [[ "$pane" == *'Use existing model'* ]]; then
    if [[ -z "${codex_model_answered[$1]:-}" ]]; then
      "$tmux_bin" -S "$1" send-keys -t codex 2
      codex_model_answered[$1]=1
    fi
    return 1
  fi
  codex_composer "$1"
}

codex_pane_tail() {
  "$tmux_bin" -S "$1" capture-pane -p -t codex 2>&1 | tail -n 15 | tr -s '\n' ' '
}

codex_first_prompt() {
  "$tmux_bin" -S "$1" send-keys -t codex -l 'Reply with the one word: ready.'
  sleep 0.5
  "$tmux_bin" -S "$1" send-keys -t codex Enter
}

codex_home_record() {
  compgen -G "$1/plugins/data/codex-envoy-$codex_market_name/codex-sessions/*.json"
}

codex_record() {
  codex_home_record "$codex_root/$1/codex-home"
}

codex_received() {
  grep -qF -- "$2" "${codex_transcript[$1]}" 2>/dev/null
}

codex_manifest_gap() {
  case " ${codex_labels[*]} " in
    *" $1 "*) ;;
    *) return 0 ;;
  esac
  told "$1"
  { [ "${#told_env[@]}" -gt 0 ] && [ "${codex_names_nats_auth:-true}" = false ]; } || return 0
  printf '; the installed codex-envoy manifest names no NATS_AUTH among its env_vars, so Codex hands the plugin'"'"'s server none and it dials with no credential'
}

codex_cwd() {
  if [ "$hosts" = plugins ]; then printf '%s' "$work/$1/cwd"; else printf '%s' "$codex_root/$1/cwd"; fi
}

codex_server_pid() {
  local pid
  if [ "$hosts" = plugins ]; then
    jq -r 'select(.ready == true) | .serverPid' "${client_out[$1]}" 2>/dev/null | head -n 1
    return 0
  fi
  for pid in $(pgrep -f 'dist/envoy-channel\.js --host codex'); do
    case $(readlink "/proc/$pid/cwd" 2>/dev/null)/ in
      "$codex_root/$1/"*)
        echo "$pid"
        return 0
        ;;
    esac
  done
  return 1
}

codex_keep_server_env() {
  local pid=""
  wait_for 60 codex_server_pid "$1" >/dev/null && pid=$(codex_server_pid "$1")
  if [ -z "$pid" ] || ! (umask 077 && cat "/proc/$pid/environ" >"$work/$1.server-environ"); then
    refuse "no plugin server process of the $1 Codex session was found to read its environment from"
  fi
}

codex_probe() {
  local label=$1 session=$2
  shift 2
  bun "$drivers/codex-probe.ts" --environ "$work/$label.server-environ" --session "$session" \
    --cwd "$(codex_cwd "$label")" -- "$(command -v natsprobe)" "$@"
}

codex_transcripts_in_evidence() {
  local label file kept
  [ "$hosts" = real ] || return 0
  for label in "${codex_labels[@]}"; do
    file=${codex_transcript[$label]:-}
    kept=$evidence/sessions/${file##*/}
    if [ -n "$file" ] && [ -s "$kept" ] && head -n 1 "$kept" | grep -qF -- "${codex_session[$label]}"; then
      pass "transcript-in-evidence ($label): $kept, the transcript of Codex session ${codex_session[$label]}"
    else
      failed "transcript-in-evidence ($label)" "the evidence the teardown left holds no transcript of Codex session ${codex_session[$label]} (its record named '$file')"
    fi
  done
}

codex_stop() {
  local sock
  [ "${#codex_tmux_sockets[@]}" = 0 ] && return 0
  mkdir -p "$evidence/sessions"
  for sock in "${codex_tmux_sockets[@]}"; do
    codex_interrupt "$sock" "$evidence/sessions/${sock##*/}-pane.txt"
  done
  for sock in "${codex_tmux_sockets[@]}"; do
    codex_reap "$sock"
  done
}

codex_interrupt() {
  "$tmux_bin" -S "$1" capture-pane -p -S - -t codex >"$2" 2>&1
  "$tmux_bin" -S "$1" send-keys -t codex C-c 2>/dev/null
  sleep 0.5
  "$tmux_bin" -S "$1" send-keys -t codex C-c 2>/dev/null
}

codex_reap() {
  for _ in $(seq 1 75); do
    "$tmux_bin" -S "$1" has-session -t codex 2>/dev/null || break
    sleep 0.2
  done
  "$tmux_bin" -S "$1" kill-server 2>/dev/null
}

codex_clean() {
  local transcript hooks
  for transcript in "$work"/codex-*/codex-home/sessions/*/*/*/rollout-*.jsonl; do
    [ -f "$transcript" ] && cp "$transcript" "$evidence/client-logs/"
  done
  for hooks in "$work"/codex-*/hooks.jsonl; do
    [ -f "$hooks" ] && cp "$hooks" "$evidence/client-logs/$(basename "$(dirname "$hooks")")-hooks.jsonl"
  done
  case ${codex_root:-} in
    */ncs-codex.??????) rm -rf -- "$codex_root" ;;
  esac
  case ${codex_tmux_dir:-} in
    /tmp/ncs-codex-tmux.*) rm -rf -- "$codex_tmux_dir" ;;
  esac
}
