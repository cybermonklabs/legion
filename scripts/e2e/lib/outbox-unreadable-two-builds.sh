# shellcheck shell=bash
# Source this file to lay a daemon driver over a tree with a different module layout.

outbox_overlay_lib=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)

daemon_dir() {
  local tree=$1 listing
  local -a files=()
  listing=$(mktemp) || return 1
  if ! find -H "$tree" -type f -path '*/internal/record/outbox.go' -print0 >"$listing"; then
    rm -f "$listing"
    printf 'could not search %s for the daemon directory\n' "$tree" >&2
    return 1
  fi
  mapfile -d '' -t files <"$listing"
  rm -f "$listing"
  if [ "${#files[@]}" -ne 1 ]; then
    printf 'expected one daemon directory in %s, found %s\n' "$tree" "${#files[@]}" >&2
    return 1
  fi
  printf '%s\n' "${files[0]%/internal/record/outbox.go}"
}

import_prefix() {
  local dir
  dir=$(daemon_dir "$1") || return 1
  prefix_of_dir "$1" "$dir"
}

prefix_of_dir() {
  local tree=$1 dir=$2 current module relative mod_json
  tree=$(CDPATH='' cd -- "$tree" && pwd -P) || return 1
  dir=$(CDPATH='' cd -- "$dir" && pwd -P) || return 1
  current=$dir
  while :; do
    if [ -f "$current/go.mod" ]; then
      mod_json=$(go mod edit -json "$current/go.mod") || return 1
      module=$(python3 -c 'import json, sys; print(json.load(sys.stdin)["Module"]["Path"])' <<<"$mod_json") || return 1
      if [ -z "$module" ]; then
        printf 'no module directive in %s/go.mod\n' "$current" >&2
        return 1
      fi
      relative=${dir#"$current"}
      printf '%s%s\n' "$module" "$relative"
      return 0
    fi
    if [ "$current" = "$tree" ] || [ "$current" = "/" ]; then
      printf 'no go.mod at or above %s within %s\n' "$dir" "$tree" >&2
      return 1
    fi
    current=${current%/*}
    [ -n "$current" ] || current=/
  done
}

lay_over_base() {
  local head=$1 base=$2 path=$3 head_dir base_dir head_prefix base_prefix
  head_dir=$(daemon_dir "$head") || return 1
  base_dir=$(daemon_dir "$base") || return 1
  head_prefix=$(prefix_of_dir "$head" "$head_dir") || return 1
  base_prefix=$(prefix_of_dir "$base" "$base_dir") || return 1
  mkdir -p "$(dirname "$base_dir/$path")" || return 1
  env GOWORK=off GO111MODULE=off go run "$outbox_overlay_lib/outbox-unreadable-overlay.go" -- \
    "$head_dir/$path" "$base_dir/$path" "$head_prefix" "$base_prefix"
}
