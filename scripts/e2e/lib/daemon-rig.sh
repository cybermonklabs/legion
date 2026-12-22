#!/usr/bin/env bash
# Shared no-agent plugin-gate setup for real daemon process proofs.
# daemon_rig_plugin ROOT HOME_DIR OMP_PATH TOKEN_PATH PROJECT [CONTRACT]
# ROOT supplies the plugin manifests. A caller using a prebuilt daemon may supply its validated
# contract; otherwise, read the contract from ROOT too.
daemon_rig_plugin() {
  local root=$1 home_dir=$2 omp=$3 token=$4 project=$5 plugins contract=${6:-}
  mkdir -p "$home_dir"
  (umask 077 && printf 'e2e-operator-%s\n' "$project" >"$token")
  cat >"$omp" <<'EOF'
#!/bin/sh
if [ "$1" = --help ]; then
  echo '      --resume-in-cwd                   Keep the launch directory with a named --resume or --restore without moving the session file'
  echo '      --session-id=<value>              Resume the session with this id (a lowercase UUID), or start a new session under it'
  exit 0
fi
if [ "$1" = models ]; then
  echo LEGION_PLUGIN_LOADED=yes >&2
  echo "LEGION_PLUGIN_LOADED_FROM=file://$HOME/.omp/plugins/node_modules/@sjawhar/pi-legion/dist/legion.js" >&2
  echo LEGION_PLUGIN_ENVOY_INTERFACE=1 >&2
  echo LEGION_ENVOY_INTERFACE=1 >&2
  echo "LEGION_ENVOY_LOADED_FROM=file://$HOME/.omp/plugins/node_modules/@sjawhar/pi-envoy/dist/envoy.js" >&2
  [ -n "${LEGION_PROMPT_AGENTS:-}" ] && echo LEGION_PROMPT_AGENTS=resolved >&2
  [ -n "${LEGION_PROMPT_AGENTS:-}" ] && [ -z "${LEGION_SKIP_AGENT_MODELS:-}" ] && echo LEGION_AGENT_MODELS=resolved >&2
  [ -n "${LEGION_PROMPT_SKILLS:-}" ] && echo LEGION_PROMPT_SKILLS=resolved >&2
  exit 0
fi
echo 'the real-process proof launches no agent' >&2
exit 1
EOF
  chmod 0755 "$omp"
  plugins="$home_dir/.omp/plugins/node_modules/@sjawhar"
  mkdir -p "$plugins/pi-legion" "$plugins/pi-envoy"
  if [ -z "$contract" ]; then
    contract=$(bash "$root/scripts/daemon-contract.sh")
  fi
  jq --argjson contract "$contract" '{name, version, legion: {daemonApiVersion: $contract}}' \
    "$root/packages/pi-legion/package.json" >"$plugins/pi-legion/package.json"
  jq '{name, version}' "$root/packages/pi-envoy/package.json" >"$plugins/pi-envoy/package.json"
}
