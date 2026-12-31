#!/usr/bin/env bash
set -euo pipefail
script_path=${BASH_SOURCE[0]}
[[ $script_path == */* ]] || script_path=./$script_path
if [[ -L $script_path ]]; then
    exec {path_fd}< <(realpath -z -- "$script_path")
    path_pid=$!
    IFS= read -r -d '' script_path <&"$path_fd" && wait "$path_pid" || exit
    exec {path_fd}<&-
fi
exec bun --no-env-file "${script_path%/*}/codex-recovery.ts" "$@"
