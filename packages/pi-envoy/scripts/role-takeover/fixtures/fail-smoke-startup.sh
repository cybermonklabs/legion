# shellcheck shell=bash disable=SC2154 # work is smoke-role-takeover.sh's scratch directory
# BASH_ENV for the retention regression: install the real EXIT trap, then fail before any
# service or smoke row starts. No Go or Bun program runs here.
trap() {
  builtin trap "$@"
  [[ "$1" == cleanup && "$2" == EXIT ]] || return 0
  mkdir -p "$work/logs/nested" "$work/client-state" "$work/private"
  printf 'client response\n' >"$work/claude.out"
  printf 'client stderr\n' >"$work/logs/claude.err"
  printf 'channel stderr\n' >"$work/logs/nested/channel.err"
  printf 'proxy response\n' >"$work/proxies/claude.jsonl"
  printf 'not diagnostic\n' >"$work/bin/executable"
  chmod +x "$work/bin/executable"
  printf 'not diagnostic\n' >"$work/client-state/envoy.json"
  printf 'not diagnostic\n' >"$work/private/not-a-log"
  mkfifo "$work/blocked.out" "$work/logs/blocked.err"
  ln -s "$work/private/not-a-log" "$work/linked.out"
  ln -s "$work/private/not-a-log" "$work/logs/linked.err"
  ln -s "$work/private" "$work/logs/linked-directory"
  exit 37
}
