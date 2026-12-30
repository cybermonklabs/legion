#!/usr/bin/env bash

a17_list_installation_repos() {
  "$1" api --paginate --jq '.repositories[].full_name' 'installation/repositories?per_page=100'
}

a17_inventory() {
  local inventory fixture=${4:-}
  inventory=$(jq -Rsc 'split("\n") | map(select(length > 0)) | sort | {count:length,repositories:.}' <<<"$1") || return 1
  jq -c --arg claim "${2,,}" --arg fixture "${fixture,,}" '
    .repositories |= map(select(ascii_downcase == $claim or ascii_downcase == $fixture))
  ' <<<"$inventory" || return 1
  jq -e --arg claim "${2,,}" --arg mode "$3" '
    (.repositories | map(ascii_downcase)) as $repos |
    all($repos[]; test("^[a-z0-9-]+/[a-z0-9._-]+$")) and
    ($repos | unique | length) == .count and
    (if $mode == "scoped" then $repos == [$claim]
     elif $mode == "wide" then .count > 1 and ($repos | index($claim) != null)
     else false end)' <<<"$inventory" >/dev/null
}

a17_role_scopes() {
  jq -en --arg claim "${1,,}" --argjson implementer "$2" --argjson reviewer "$3" '
    def scoped: .count == 1 and (.repositories | map(ascii_downcase)) == [$claim];
    ($implementer | scoped) and ($reviewer | scoped)
  ' >/dev/null
}

a17_permission_refusal() {
  [ "$2" = 1 ] &&
    [[ $1 = 'gh: Resource not accessible by integration (HTTP 403)' || $1 = 'gh: Not Found (HTTP 404)' ]]
}

a17_observe_write_scope() {
  [ -n "${GH_CONFIG_DIR:-}" ] && [ -z "${GH_TOKEN:-}${GITHUB_TOKEN:-}" ] ||
    { echo "A17 observer: expected gh's own credential directory" >&2; return 125; }
  (umask 077; set -C; a17_list_installation_repos "$1" >"$2/write-repositories.txt") ||
    { echo "A17 observer: cannot read the write credential's repository inventory" >&2; return 125; }
}

install_a17_gh_observer() {
  local work=${1:?observer work directory}
  {
    printf '%s\n' '#!/bin/bash' 'set -eu'
    declare -f a17_list_installation_repos a17_permission_refusal a17_observe_write_scope || return 1
    cat <<'SH'
root=${0%/*}
real=$root/realbin/gh
implementer=$root/a17-implementer
if [ -s "$implementer/marker" ] && [ ! -e "$implementer/argv.json" ]; then
  marker=$(<"$implementer/marker")
  for arg; do
    if [[ "$arg" == *"$marker"$'\n\n<!-- legion:'* ]]; then
      a17_observe_write_scope "$real" "$implementer"
      jq -cn --args '$ARGS.positional' -- "$@" >"$implementer/argv.json" || exit 125
      break
    fi
  done
fi
probe=$root/a17-armed
if [ -f "$probe/argv" ]; then
  mapfile -d '' -t expected <"$probe/argv"
  actual=("$@")
  same=1
  if [ "$#" = "${#expected[@]}" ]; then
    for i in "${!actual[@]}"; do
      [ "${actual[$i]}" = "${expected[$i]}" ] || same=0
    done
  else
    same=0
  fi
  if [ "$same" = 1 ]; then
    a17_observe_write_scope "$real" "$probe"
    if [ -f "$probe/read-argv" ]; then
      mapfile -d '' -t read_args <"$probe/read-argv"
      [ "${#read_args[@]}" = 6 ] || exit 125
      code=0
      response=$("$real" "${read_args[@]}" 2>&1 >/dev/null) || code=$?
      if a17_permission_refusal "$response" "$code"; then
        printf '%s\n' "$response" >"$probe/scoped-read-result.txt"
      elif [ "$code" = 0 ]; then
        printf 'accessible\n' >"$probe/scoped-read-result.txt"
      else
        echo "A17 observer: the named-file GET did not return a GitHub permission verdict" >&2
        exit 125
      fi
    fi
  fi
fi
exec "$real" "$@"
SH
  } >"$work/a17-gh-observer" && chmod 0700 "$work/a17-gh-observer"
}
