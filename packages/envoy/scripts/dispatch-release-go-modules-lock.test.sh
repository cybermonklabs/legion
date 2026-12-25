#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/dispatch-release-go-modules-lock.sh"
lock="$script_dir/dispatch-release-go-modules.lock"

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../../bazel/sh/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

passes() { bash "$script" --check "$1" 2>"$work/err" && echo true || echo false; }
refused() {
  if bash "$script" --check "$1" 2>"$work/err"; then
    echo false
  else
    contains "$(<"$work/err")" "$1 does not match its digest line"
  fi
}
# A copy that differs from the lock in exactly one line, so a refusal cannot come from an empty file.
one_line_off() { [[ $(diff "$lock" "$1" | grep -E '^[0-9]') =~ ^[0-9]+[acd][0-9]+$ ]] && echo true || echo false; }

echo "the lock's lines and its digest line"
check "the checked-in lock passes" "$(passes "$lock")"

awk '!(/^file / && !dropped++)' "$lock" >"$work/dropped"
check "a copy without its first file row is one line off" "$(one_line_off "$work/dropped")"
check "a lock without one file row is refused" "$(refused "$work/dropped")"

awk '/^file / && !added++ { print } { print }' "$lock" >"$work/added"
check "a copy with a file row twice is one line off" "$(one_line_off "$work/added")"
check "a lock with a file row added is refused" "$(refused "$work/added")"

awk '/^commit / && !moved++ { $2 = "0000000000000000000000000000000000000000" } { print }' "$lock" >"$work/moved"
check "a copy with one commit row changed is one line off" "$(one_line_off "$work/moved")"
check "a lock with a commit row changed by hand is refused" "$(refused "$work/moved")"

sed 1d "$lock" >"$work/undigested"
check "a lock without its digest line is refused" "$(refused "$work/undigested")"

summary "dispatch-release-go-modules-lock.sh --check"
