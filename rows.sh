set -uo pipefail
root=$PWD
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
run() {
  local name=$1 dir=$2 file=$3; shift 3
  local out="/work/tmp/o.$name.$(basename "$file")"
  (cd "$root/packages/$dir" && timeout -k 2 600 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$file" "$@") > "$out" 2>&1
  echo "CTL $name $file exit $? $(grep -cE '^\(pass\)' "$out") pass $(grep -cE '^\(fail\)' "$out") fail"
  grep -E '^\(fail\)|Cannot find|SyntaxError|^error:' "$out" | sort -u | head -14 | sed "s/^/  $name: /"
  [ "$name" != base ] || grep -B32 -E '^\(fail\)' "$out" | tail -130
}
each() {
  git apply "$root/ctl/$1.patch" || { echo "CTL $1 not applied"; return; }
  "$2" "$1"; git checkout -q -- packages
}
hook() { run "$1" claude-envoy tests/open-asks-hook.test.ts -t "a SessionStart of a fork"; }
transport() { run "$1" envoy-client src/host/session-transport.test.ts; }
roles() { run "$1" claude-envoy tests/claude-native-roles.test.ts; }
cards() { run "$1" claude-envoy tests/claude-cleared-cards.test.ts; }
omp() { run "$1" pi-envoy src/host-records-native.test.ts; }
mail() { run "$1" claude-envoy tests/claude-native-mail.test.ts; run "$1" envoy-client src/host/card-correlation.test.ts; }
naming() { transport "$1"; roles "$1"; omp "$1"; }
for d in envoy-client claude-envoy pi-envoy; do (cd packages/$d && timeout 600 bun run typecheck) > /work/tmp/t.$d 2>&1; echo "CTL types $d exit $?"; grep 'error TS' /work/tmp/t.$d | head -20; done
bunx biome check --diagnostic-level=warn --max-diagnostics=40 packages/claude-envoy packages/envoy-client packages/pi-envoy > /work/tmp/biome 2>&1; echo "CTL biome exit $?"; grep -vE '^\s*$' /work/tmp/biome | tail -60
hook base; naming base; cards base; mail base
run base claude-envoy tests/envoy-role-claim.test.ts; run base claude-envoy tests/native-channel.test.ts; run base claude-envoy tests/session-identity.test.ts
each no-note hook; each no-naming naming; each no-cards cards; each no-wait roles; each no-entry omp; each no-order mail; each one-end mail
