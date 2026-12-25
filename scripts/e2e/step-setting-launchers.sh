#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)

usage() {
  cat <<'EOF'
Usage: bash scripts/e2e/step-setting-launchers.sh
Reads every launcher of Dispatch's server in this checkout against
scripts/e2e/testdata/compose-step-setting/launchers.tsv: each listed file sets
DISPATCH_NATIVE_REMOVAL_STEP itself, starts the server through a named file that sets it, or starts
no server, for a reason the table gives. Needs git and bash 4 or newer.
EOF
}
case ${1:-} in
  -h | --help)
    usage
    exit 0
    ;;
  '') ;;
  *)
    usage >&2
    exit 2
    ;;
esac

step=DISPATCH_NATIVE_REMOVAL_STEP
table=$root/scripts/e2e/testdata/compose-step-setting/launchers.tsv

fail() {
  echo "launcher list read: FAIL: $*" >&2
  exit 1
}

# A comment that names the step sets nothing, so its lines are left out.
step_lines() {
  grep -n -F "$step" "$root/$1" 2>/dev/null | grep -v -E '^[0-9]+:[[:space:]]*(#|//|\*)' || true
}

declare -A kind=() detail=()
problems=()
while IFS=$'\t' read -r path row_kind row_detail; do
  [ -n "$path" ] || continue
  [ -z "${kind[$path]+set}" ] || problems+=("$path: the table holds two rows of it")
  kind[$path]=$row_kind
  detail[$path]=$row_detail
done <"$table"
mapfile -t listed < <(git -C "$root" grep -l -E 'envoy-dispatch|[.]/cmd/dispatch|dispatchd' -- '*.sh' '*.ts' '*.yml' '*.yaml' ':!**/.changes/**' | LC_ALL=C sort)
[ "${#listed[@]}" -gt 0 ] || fail "the list read names no file"
declare -A is_listed=()
for path in "${listed[@]}"; do
  is_listed[$path]=1
  target=$path
  case ${kind[$path]:-} in
    sets | via)
      [ "${kind[$path]}" = sets ] || target=${detail[$path]}
      setting_lines=$(step_lines "$target")
      if [ -z "$setting_lines" ]; then
        problems+=("$path starts the server, and $target holds no line that sets $step")
        continue
      fi
      while IFS= read -r line; do
        if [ "$target" = "$path" ]; then
          printf '%s:%s\n' "$path" "$line"
        else
          printf '%s via %s:%s\n' "$path" "$target" "$line"
        fi
      done <<<"$setting_lines"
      ;;
    none)
      if [ -z "${detail[$path]}" ]; then
        problems+=("$path: its none row gives no reason")
        continue
      fi
      printf '%s: starts no server: %s\n' "$path" "${detail[$path]}"
      ;;
    '') problems+=("$path: the list read names it and the table has no row; say which line sets $step for its start, or why it starts no server") ;;
    *) problems+=("$path: its row's kind ${kind[$path]} is none of sets, via and none") ;;
  esac
done
for path in "${!kind[@]}"; do
  [ -n "${is_listed[$path]:-}" ] || problems+=("$path: a row of the table names a file the list read does not")
done
if [ "${#problems[@]}" -gt 0 ]; then
  printf '   %s\n' "${problems[@]}" >&2
  fail "${#problems[@]} launcher problem(s) above"
fi
echo "launcher list read: PASS: ${#listed[@]} files listed, each classified"
