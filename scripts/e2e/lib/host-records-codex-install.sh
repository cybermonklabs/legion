#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
fail() { printf 'host-records-codex-install: %s\n' "$*" >&2; exit 1; }
usage() {
  printf '%s\n' \
    'usage: host-records-codex-install.sh cli <work>' \
    '       host-records-codex-install.sh pack <work> <tree>' \
    '       host-records-codex-install.sh plugin <packed work> <home root> <codex binary> first|upgrade' >&2
  exit 2
}
# shellcheck source-path=SCRIPTDIR source=codex-host.sh
. "$root/scripts/e2e/lib/codex-host.sh"
# shellcheck source-path=SCRIPTDIR source=../../../packages/dispatch/e2e/acceptance/outside-agent-codex-install.sh
. "$root/packages/dispatch/e2e/acceptance/outside-agent-codex-install.sh"

install_cli() {
  local pin
  [ "$(uname -sm)" = 'Linux x86_64' ] || fail 'only the Linux x64 Codex build is pinned'
  pin=$(<"$root/.codex-pin")
  [ "${pin%%[[:space:]]*}" = "$codex_release" ] || fail ".codex-pin names ${pin%%[[:space:]]*}, and the pinned integrities are those of $codex_release"
  mkdir -p "$work/logs"
  codex_install_pinned "$work/codex" "$work/logs" fail "$PATH" "$work/npm-home"
  jq -n --arg binary "$codex_bin" --arg version "$codex_reported" --arg sha256 "$(sha256sum "$codex_bin" | cut -d' ' -f1)" \
    --rawfile integrity "$work/logs/codex-integrity.txt" \
    '{binary:$binary,version:$version,sha256:$sha256,integrity:$integrity}' >"$work/cli.json.tmp"
  mv "$work/cli.json.tmp" "$work/cli.json"
}

pack() {
  local tree=$1 tarballs
  mkdir -p "$work/logs"
  codex_build_market "$tree"
  tarballs=("$work"/codex-pack/*.tgz)
  jq --arg tree "$tree" --arg name "$codex_market_name" --arg tarball "$(sha256sum "${tarballs[0]}" | cut -d' ' -f1)" \
    '{tree:$tree,market:$name,version:.version,tarballSHA256:$tarball,
      namesProofVariable:any(.mcpServers.envoy.env_vars[]; . == "LEGION_HOST_RECORDS_PROOF_DIR")}' \
    "$codex_manifest" >"$work/plugin.json.tmp"
  mv "$work/plugin.json.tmp" "$work/plugin.json"
}

install_plugin() {
  local packed=$1 home=$2 step=$4 installed log
  codex_bin=$3
  log=$home/plugin-install.log
  codex_market_name=$(jq -er .market "$packed/plugin.json")
  codex_plugin_version=$(jq -er .version "$packed/plugin.json")
  rm -rf -- "$home/codex-market"
  cp -R "$packed/codex-market" "$home/codex-market"
  codex_plugin=$home/codex-market/plugins/codex-envoy
  codex_manifest=$codex_plugin/.codex-plugin/plugin.json
  work=$home
  case $step in
    first) codex_install_plugin "$home" "$home/c" "$home/h" "$home/t" "$log" ;;
    upgrade)
      env -i PATH="$PATH" HOME="$home/h" CODEX_HOME="$home/c" TMPDIR="$home/t" "$codex_bin" plugin add "codex-envoy@$codex_market_name" >>"$log" 2>&1 ||
        fail "codex plugin add did not install the later build; see $log"
      ;;
    *) usage ;;
  esac
  installed=$home/c/plugins/cache/$codex_market_name/codex-envoy/$codex_plugin_version
  diff -r "$codex_plugin" "$installed" >"$home/plugin-$step.diff" ||
    fail "Codex installed other files than the packed plugin at $installed; see $home/plugin-$step.diff"
}

[ "$#" -ge 2 ] || usage
mkdir -p "$2"
work=$(cd "$2" && pwd -P)
case $1 in
  cli) [ "$#" = 2 ] || usage; install_cli ;;
  pack) [ "$#" = 3 ] || usage; pack "$3" ;;
  plugin) [ "$#" = 5 ] || usage; install_plugin "$work" "$3" "$4" "$5" ;;
  *) usage ;;
esac
