# shellcheck shell=bash

starttime() { sed 's/.*) //' "/proc/$1/stat" 2>/dev/null | cut -d' ' -f20; }

alive() {
  local pid st
  read -r pid st <"$1" 2>/dev/null || return 1
  [ -n "$pid" ] && [ "$(starttime "$pid")" = "$st" ]
}

kit_npm_install() {
  mkdir -p "$1" && npm install --prefix "$1" --no-audit --no-fund --ignore-scripts "$2" >&2
}

sdk_example_bin() {
  local dir=$cache/sdk-example-agent-0.20.0
  [ -x "$dir/bin/agent" ] || (cd "$cache" && GOBIN=$dir/bin go install github.com/coder/acp-go-sdk/example/agent@v0.20.0 >&2)
  echo "$dir/bin/agent"
}

claude_bin() {
  local dir=$cache/claude-agent-acp-0.118.1
  [ -x "$dir/node_modules/.bin/claude-agent-acp" ] || kit_npm_install "$dir" @agentclientprotocol/claude-agent-acp@0.118.1
  echo "$dir/node_modules/.bin/claude-agent-acp"
}

omp_agent_lines() {
  local pair=$1 omp_env=() name
  mkdir -p "$pair/agent-home/omp-sessions"
  printf 'memory:\n  backend: "off"\n' >"$pair/agent-home/omp-config.yml"
  for name in HOME PATH TERM LANG TMPDIR OMP_PROFILE PI_CODING_AGENT_DIR OMP_SKIP_SETUP; do
    [ -z "${!name+set}" ] || omp_env+=("$name=${!name}")
  done
  printf 'set -- env -i'
  printf ' %q' "${omp_env[@]}"
  printf ' %q acp --no-extensions --no-skills --no-rules --no-context-files --config=%q --session-dir %q\n' \
    "${ACP_KIT_OMP:-omp}" "$pair/agent-home/omp-config.yml" "$pair/agent-home/omp-sessions"
}

claude_agent_lines() {
  local pair=$1
  mkdir -p "$pair/agent-home/claude"
  printf 'export CLAUDE_CONFIG_DIR=%q\n' "$pair/agent-home/claude"
  [ -z "${ACP_KIT_ANTHROPIC_BASE_URL:-}" ] || printf 'export ANTHROPIC_BASE_URL=%q\n' "$ACP_KIT_ANTHROPIC_BASE_URL"
  [ -z "${ACP_KIT_ANTHROPIC_KEY_FILE:-}" ] || printf 'ANTHROPIC_API_KEY=$(cat %q) && export ANTHROPIC_API_KEY\n' "$ACP_KIT_ANTHROPIC_KEY_FILE"
  [ -z "${ACP_KIT_CLAUDE_MODEL:-}" ] || printf 'export ANTHROPIC_MODEL=%q\n' "$ACP_KIT_CLAUDE_MODEL"
  [ -z "${ACP_KIT_ANTHROPIC_HEADERS:-}" ] || printf 'export ANTHROPIC_CUSTOM_HEADERS=%q\n' "$ACP_KIT_ANTHROPIC_HEADERS"
  printf 'set -- %q\n' "$(claude_bin)"
}

agent_lines() {
  local agent=$1 pair=$2
  case $agent in
    sdk-example) printf 'set -- %q\n' "$(sdk_example_bin)" ;;
    broken) printf 'set -- sh -c %q %q\n' 'printf "not json\n"; exec "$0"' "$(sdk_example_bin)" ;;
    legion | legion-split) legion_agent_lines "$agent" "$pair" "$work" ;;
    omp) omp_agent_lines "$pair" ;;
    claude) claude_agent_lines "$pair" ;;
  esac
}

write_agent_script() {
  local agent=$1 pair=$2 kv name
  echo '#!/bin/sh'
  printf 'export PATH=%q\n' "$PATH"
  for kv in "${client_envs[@]}"; do
    name=${kv%%=*}
    if [ -n "${!name+set}" ]; then printf 'export %s=%q\n' "$name" "${!name}"; else printf 'unset %s\n' "$name"; fi
  done
  agent_lines "$agent" "$pair" || return 1
  cat <<EOF
pair=$(printf %q "$pair")
run=\$(sed -n 1p "\$pair/run") inject=\$(sed -n 2p "\$pair/run")
base=tap-\$run && [ "\$run" = run1 ] && base=tap
name=\$base n=1
until mkdir "\$pair/pids/\$name.claim" 2>/dev/null; do n=\$((n + 1)) && name=\$base-\$n; done
echo \$\$ "\$(sed 's/.*) //' /proc/\$\$/stat | cut -d' ' -f20)" >"\$pair/pids/\$name.tap"
printf '=== %s %s\n' "\$(date -u +%Y-%m-%dT%H:%M:%SZ)" "\$name" >>"\$pair/agent.stderr"
date +%s.%N >"\$pair/pids/\$name.start"
exec $(printf %q "$ACP_KIT_HARNESS_LEGION") tap --log "\$pair/\$name.jsonl" \${inject:+--inject "after-response:session/prompt=\$inject"} -- \\
  sh -c 'echo \$\$ "\$(sed "s/.*) //" /proc/\$\$/stat | cut -d" " -f20)" >"\$0" && exec "\$@"' "\$pair/pids/\$name.agent" "\$@" 2>>"\$pair/agent.stderr"
EOF
}
