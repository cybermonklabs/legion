set -uo pipefail
root=$PWD
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
run() {
  local dir=$1 name=$2; shift 2
  (cd "$root/packages/$dir" && timeout -k 2 240 bun test --timeout=30000 --preload @legion/test-fixtures/row-deadline "$@") > "/work/tmp/o.$name.$dir" 2>&1
  echo "CTL $name $dir exit $? $(grep -cE '^\(pass\)' "/work/tmp/o.$name.$dir") pass $(grep -cE '^\(fail\)' "/work/tmp/o.$name.$dir") fail"
  grep -E '^\(fail\)|Cannot find|SyntaxError' "/work/tmp/o.$name.$dir" | sort -u | head -12 | sed "s/^/  $name: /"
}
all() {
  local name=$1
  run envoy-client "$name" src/host/relay-alone.test.ts src/host/session-transport.test.ts src/host/session-mail-host.test.ts src/host/native-removals.test.ts src/host/native-build.test.ts src/host/transport-path.test.ts
  case $name in
    base|released-*|loads-on-demand)
      run claude-envoy "$name" tests/envoy-channel-paths.test.ts
      run pi-envoy "$name" extensions/native-modules.test.ts extensions/nats-broker-trade.test.ts ;;
  esac
}
all base
for c in "$root"/ctl/*/; do
  n=$(basename "$c")
  (cd "$c" && find . -type f) | while read -r f; do mkdir -p "/work/tmp/keep/$(dirname "$f")"; cp "$root/$f" "/work/tmp/keep/$f"; cp "$c$f" "$root/$f"; done
  all "$n"
  (cd "$c" && find . -type f) | while read -r f; do cp "/work/tmp/keep/$f" "$root/$f"; done
done
