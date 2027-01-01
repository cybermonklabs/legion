set -uo pipefail
root=$PWD; kind=$(cat kind)
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
run() {
  local name=$1 dir=$2 file=$3; shift 3
  local out="/work/tmp/o.$name.$(basename "$file")"
  (cd "$root/packages/$dir" && timeout -k 2 600 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$file" "$@") > "$out" 2>&1
  echo "CTL $name $file exit $? $(grep -cE '^ *[0-9]+ pass' "$out")/$(grep -oE '^ *[0-9]+ (pass|fail)' "$out" | tr -s ' \n' ' ')"
  grep -E '^\(fail\)|Cannot find|SyntaxError|^error: ' "$out" | sort -u | head -12 | sed "s/^/  $name: /"
  [ "$name" != base ] || grep -B30 -E '^\(fail\)' "$out" | tail -90
}
each() { git apply "$root/ctl/$1.patch" || { echo "CTL $1 not applied"; return; }; "$2" "$1"; git checkout -q -- packages; }
stop() { run "$1" claude-envoy tests/claude-native-mail.test.ts; run "$1" pi-envoy src/host-records-native-stops.test.ts; }
saves() { run "$1" claude-envoy tests/codex-removals.test.ts; }
held() { run "$1" envoy-client src/host/session-mail-host.test.ts; run "$1" pi-envoy src/host-records-native.test.ts; run "$1" claude-envoy tests/native-channel.test.ts; }
if [ "$kind" = stop ]; then stop base; saves base; each no-stop stop; each no-saves saves; else held base; each no-held held; fi
