set -uo pipefail
root=$PWD
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd "$root/packages/claude-envoy"
one() {
  local form=$1 n=$2; shift 2
  local out="/work/tmp/h.$form.$n" code=0
  mkdir -p "/work/tmp/t.$form.$n"
  TMPDIR="/work/tmp/t.$form.$n" timeout -k 2 90 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > "$out" 2>&1 || code=$?
  rm -rf "/work/tmp/t.$form.$n"
  echo "$form $code $(grep -cE '^\(fail\)' "$out")"
}
export -f one
for form in alone workers; do
  flag=(); files=(tests/claude-native-roles.test.ts)
  [ $form = alone ] || { flag=(--parallel=4); files+=(tests/native-channel.test.ts); }
  for n in $(seq 150); do
    while [ "$(jobs -rp | wc -l)" -ge 5 ]; do wait -n; done
    one $form "$n" "${flag[@]}" "${files[@]}" >> "/work/tmp/sum.$form" &
  done
  wait
  echo "CTL $form of 150: (form, exit, failed rows)"; sort "/work/tmp/sum.$form" | uniq -c | sed 's/^/CTL  /'
done
