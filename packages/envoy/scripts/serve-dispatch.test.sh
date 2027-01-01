#!/usr/bin/env bash
set -uo pipefail

script=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)/serve-dispatch.sh
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/serve-dispatch-test.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
failed=0

cat >"$work/server" <<'EOF'
#!/usr/bin/env bash
if [[ $BUILD == before-subcommands && -z ${DATABASE_URL-} ]]; then
  exit 1
fi
if [[ "$*" == 'migrate --help' && $BUILD != before-subcommands ]]; then
  [[ $BUILD == with-step ]]
  exit
fi
arguments='serve '
(($# == 0)) || printf -v arguments '%q ' "$@"
printf '%spid=%s database=%s step=%s fd=%s\n' "$arguments" "$$" "${DATABASE_URL-unset}" \
  "${DISPATCH_MIGRATE_STEP-unset}" "${DISPATCH_LISTEN_FD-unset}" >>"$CALLS"
if [[ ${1-} == migrate ]]; then
  exit "$STEP_EXIT"
fi
read -r passed <&"$DISPATCH_LISTEN_FD"
printf 'passed=%s\n' "$passed" >>"$CALLS"
exit 7
EOF
chmod +x "$work/server"

serve() {
  local build=$1 step_exit=$2
  shift 2
  sed -e "s|\$BUILD|$build|; s|\$STEP_EXIT|$step_exit|; s|\$CALLS|$work/calls|" "$work/server" >"$work/$build"
  chmod +x "$work/$build"
  : >"$work/calls"
  env -i PATH="$PATH" DATABASE_URL=postgres://given DISPATCH_LISTEN_FD=3 \
    bash "$script" "$work/$build" "$@" 3<<<socket >"$work/out" 2>&1 &
  started=$!
  wait "$started"
  status=$?
}

expect() {
  local name=$1 want_status=$2 want_calls=$3 calls
  calls=$(<"$work/calls")
  if [[ $status == "$want_status" && $calls == "$want_calls" ]]; then
    printf 'ok: %s\n' "$name"
    return
  fi
  printf 'FAIL: %s\nexit %s, want %s\ncalls:\n%s\nwant:\n%s\noutput:\n%s\n' \
    "$name" "$status" "$want_status" "$calls" "$want_calls" "$(<"$work/out")"
  failed=1
}

serve without-step 0 --flag 'two words'
expect 'a build without the command starts alone' 7 \
  "--flag two\\ words pid=$started database=postgres://given step=unset fd=3
passed=socket"

serve before-subcommands 0
expect 'a build that ignores its arguments is not served by the probe' 7 \
  "serve pid=$started database=postgres://given step=unset fd=3
passed=socket"

serve with-step 5
step_pid=$(sed -n 's/.* pid=\([0-9]*\) .*/\1/p' "$work/calls")
expect 'a step that fails ends with its status and serves nothing' 5 \
  "migrate pid=$step_pid database=postgres://given step=unset fd=unset"

serve with-step 0 --flag 'two words'
step_pid=$(sed -n '1s/.* pid=\([0-9]*\) .*/\1/p' "$work/calls")
expect 'a step that passes runs before the server, which keeps the process and the descriptor' 7 \
  "migrate pid=$step_pid database=postgres://given step=unset fd=unset
--flag two\\ words pid=$started database=postgres://given step=on fd=3
passed=socket"

exit "$failed"
