set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy
run() { timeout -k 2 90 bun test --timeout=30000 --preload @legion/test-fixtures/row-deadline "tests/$1.test.ts" -t "while a server of another terminal answers it" > "$2" 2>&1; }
many() {
  for w in $(seq 1 "$2"); do
    (for i in $(seq 1 "$3"); do
      o=/work/tmp/o.$1.$w.$i
      if run "$1" "$o"; then echo "GREEN"; else echo "RED"; grep -aE '^\(fail\)|^error' "$o" | cut -c1-260 | head -4; fi
    done) > "/work/tmp/w.$1.$w" &
  done
  wait
  echo "== $1 under load: $(cat /work/tmp/w.$1.* | grep -cx GREEN) green, $(cat /work/tmp/w.$1.* | grep -cx RED) red"
  cat /work/tmp/w.$1.* | grep -vxE 'GREEN|RED' | sed 's/ \[.*//' | sort | uniq -c | head -8
}
nproc
many mod-switch-a 48 3
many mod-switch 48 3
for v in mod-switch-b mod-switch-c; do
  run $v /work/tmp/$v; echo "== $v exit $?"; grep -aE '^\((pass|fail)\)|^error' /work/tmp/$v | cut -c1-260
done
