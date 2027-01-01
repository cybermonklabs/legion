set -uo pipefail
root=$PWD
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
run() {
  local dir=$1 name=$2; shift 2
  (cd "$root/packages/$dir" && timeout -k 2 240 bun test --timeout=30000 --preload @legion/test-fixtures/row-deadline "$@") > "/work/tmp/o.$name.$dir" 2>&1
  echo "CTL $name $dir exit $? $(grep -cE '^\(pass\)' "/work/tmp/o.$name.$dir") pass $(grep -cE '^\(fail\)' "/work/tmp/o.$name.$dir") fail"
  grep -E '^\(fail\)|Cannot find|SyntaxError' "/work/tmp/o.$name.$dir" | sort -u | head -12 | sed "s/^/  $name: /"
}
all() { run envoy-client "$1" src/host/session-mail-host.test.ts; run pi-envoy "$1" extensions/admission-socket.test.ts; }
all base
for p in "$root"/ctl/*.patch; do
  n=$(basename "$p" .patch)
  git apply "$p" || patch -p1 -s < "$p" || { echo "CTL $n not applied"; git checkout -q -- packages; continue; }
  all "$n"
  git checkout -q -- packages
done
