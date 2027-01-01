set -uo pipefail
root=$PWD
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
run() {
  local dir=$1 name=$2; shift 2
  local out="/work/tmp/o.$name.$dir"
  (cd "$root/packages/$dir" && timeout -k 2 600 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@") > "$out" 2>&1
  echo "CTL $name $dir exit $? $(grep -cE '^\(pass\)' "$out") pass $(grep -cE '^\(fail\)' "$out") fail"
  grep -E '^\(fail\)|Cannot find|SyntaxError' "$out" | sort -u | head -14 | sed "s/^/  $name: /"
  [ "$name" != base ] || grep -B28 -E '^\(fail\)' "$out" | tail -120
}
each() {
  git apply "$root/ctl/$1.patch" || { echo "CTL $1 not applied"; return; }
  "$2" "$1"; git checkout -q -- packages
}
limit() { run claude-envoy "$1" tests/mod-link.test.ts tests/mod-post-limit.test.ts; }
limit base
for c in no-queue no-answer no-again; do each $c limit; done
