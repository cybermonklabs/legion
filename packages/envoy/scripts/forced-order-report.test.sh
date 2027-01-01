#!/usr/bin/env bash
set -euo pipefail

scripts=$PWD/packages/envoy/scripts
work=${TEST_TMPDIR:?Bazel sets TEST_TMPDIR}/forced-order-report
rm -rf "$work"
root=$work/src/_main
mkdir -p "$root/packages/envoy/scripts" "$root/packages/envoy/pkg" "$root/module/pkg" "$root/bin" "$work/tmp"
install -m 755 "$scripts"/{forced-order.sh,forced-order-run.sh,go-test-report.sh} "$root/packages/envoy/scripts/"
failed=0

cat > "$root/bin/pkg.test" <<'EOF'
#!/usr/bin/env bash
[ "$1" != -test.list ] || printf 'TestForcedOrderOne\nTestForcedOrderTwo\n'
EOF
cat > "$root/bin/test2json" <<'EOF'
#!/usr/bin/env bash
package=$3
pattern=${*: -1}
sub=
[[ $pattern != */* ]] || sub=${pattern#*/}
pattern=${pattern%%/*}
first=${sub%%/*}
second=
[[ $sub != */* ]] || second=${sub#*/}
count=1
for arg; do [[ $arg != -test.count=* ]] || count=${arg#-test.count=}; done
[[ ${#count} -le 4 ]] || { echo "stub test2json: -test.count=$count is more runs than this stub makes" >&2; exit 3; }
[ "${STUB:-}" != one-run-short ] || count=$((count - 1))
status=0
for ((run = 0; run < count; run++)); do
  for name in TestForcedOrderOne TestForcedOrderTwo; do
    [[ $name =~ $pattern ]] || continue
    result=pass
    [ "$name:${STUB:-}" != TestForcedOrderTwo:case-fails ] || { result=fail status=1; }
    [ "$name:${STUB:-}" != TestForcedOrderTwo:case-skips ] || result=skip
    printf '{"Action":"run","Package":"%s","Test":"%s"}\n' "$package" "$name"
    subnames=sub
    [ "${STUB:-}" != siblings-once ] || subnames='sub sub_old'
    for subname in $subnames; do
      [[ -n $sub && ${STUB:-} != no-subtest ]] || continue
      [[ $subname =~ $first || $subname == sub_old ]] || continue
      case ${STUB:-} in
        subtest-once | nested-once) ((run == 0)) || continue ;;
        siblings-once) [[ $subname == sub_old ]] || ((run == 0)) || continue ;;
      esac
      printf '{"Action":"run","Package":"%s","Test":"%s/%s"}\n' "$package" "$name" "$subname"
      if [ "${STUB:-}" = nested-once ]; then
        for child in a b; do
          printf '{"Action":"run","Package":"%s","Test":"%s/%s/%s"}\n' "$package" "$name" "$subname" "$child"
          printf '{"Action":"pass","Package":"%s","Test":"%s/%s/%s","Elapsed":0.1}\n' "$package" "$name" "$subname" "$child"
        done
      fi
      if [[ -n $second && a =~ $second ]] && { [ "${STUB:-}" != deep-once ] || ((run == 0)); }; then
        printf '{"Action":"run","Package":"%s","Test":"%s/%s/a"}\n' "$package" "$name" "$subname"
        printf '{"Action":"pass","Package":"%s","Test":"%s/%s/a","Elapsed":0.1}\n' "$package" "$name" "$subname"
      fi
      printf '{"Action":"pass","Package":"%s","Test":"%s/%s","Elapsed":0.2}\n' "$package" "$name" "$subname"
    done
    printf '{"Action":"%s","Package":"%s","Test":"%s","Elapsed":0.5}\n' "$result" "$package" "$name"
  done
done
[ "${STUB:-}" != process-fails ] || status=3
verdict=pass
[ "$status" = 0 ] || verdict=fail
printf '{"Action":"%s","Package":"%s"}\n' "$verdict" "$package"
exit "$status"
EOF
chmod +x "$root/bin/pkg.test" "$root/bin/test2json"
printf 'pkg.test\texample.com/pkg\tpkg\n' > "$root/bin/manifest"
echo v0 > "$root/bin/nats-version"

run() {
  local script=$1 name=$2 stub=$3 report=$4 status=0
  local args=(module example.com bin bin/test2json ./pkg)
  [ "$script" != forced-order.sh ] || args=(-binaries bin ./pkg)
  env -u RUNNER_TEMP -u LEGION_DEADLINE_END -u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX -u GO_TEST_TIMEOUT \
    -u FORCED_ORDER_CASE -u FORCED_ORDER_COUNT -u FORCED_ORDER_MAY_SKIP \
    TEST_SRCDIR="$work/src" TEST_TMPDIR="$work/tmp" TEST_TIMEOUT=60 TEST_UNDECLARED_OUTPUTS_DIR="$work/outputs-$script" \
    STUB="$stub" XML_OUTPUT_FILE="$report" ${SHARD:+TEST_TOTAL_SHARDS=2 TEST_SHARD_INDEX=$SHARD TEST_SHARD_STATUS_FILE=$work/shard-status} \
    ${COUNT+"FORCED_ORDER_COUNT=$COUNT"} ${CASE+"FORCED_ORDER_CASE=$CASE"} ${MAY_SKIP+"FORCED_ORDER_MAY_SKIP=$MAY_SKIP"} \
    bash "$root/packages/envoy/scripts/$script" "${args[@]}" > "$work/$script-$name.out" 2>&1 || status=$?
  echo "$status"
}

check() {
  local script=$1 name=$2 stub=$3 want_status=$4 want_cases=$5 report=${6:-$work/$1-$2.xml} status cases
  status=$(run "$script" "$name" "$stub" "$report")
  cases=
  [ ! -e "$report" ] ||
    cases=$(sed -nE 's/.*<testcase [^>]*name="([^"]*)"[^>]*>(<failure)?.*/\1\2/p' "$report" | sort | paste -sd' ' -)
  if [ "$status" = "$want_status" ] && [ "$cases" = "$want_cases" ] && { [ -n "$want_cases" ] || [ ! -e "$report" ]; }; then
    echo "PASS: $script: $name"
  else
    failed=1
    echo "FAIL: $script: $name: exit $status and cases '$cases', want exit $want_status and '$want_cases'" >&2
    cat "$work/$script-$name.out" >&2
  fi
}

for script in forced-order.sh forced-order-run.sh; do
  mkdir -p "$work/outputs-$script"
  printf '{"Action":"fail","Package":"example.com/pkg","Test":"TestForcedOrderStale"}\n' \
    > "$work/outputs-$script/TestForcedOrderStale.AAAAAA.jsonl"
  check "$script" passes '' 0 'TestForcedOrderOne TestForcedOrderTwo'
  check "$script" a-case-fails case-fails 1 'TestForcedOrderOne TestForcedOrderTwo<failure'
  check "$script" the-process-fails process-fails 1 ''
  check "$script" passes-and-cannot-report '' 1 '' "$work/absent/test.xml"
  check "$script" fails-and-cannot-report case-fails 1 '' "$work/absent/test.xml"
done
for shard in 0 1; do
  CASE=TestForcedOrderTwo/sub COUNT=3 SHARD=$shard check forced-order-run.sh "a-subtest-case-repeats-only-its-case-on-shard-$shard" '' 0 'TestForcedOrderTwo TestForcedOrderTwo/sub'
done
MAY_SKIP=TestForcedOrderTwo check forced-order-run.sh a-skip-that-FORCED_ORDER_MAY_SKIP-allows case-skips 0 'TestForcedOrderOne TestForcedOrderTwo'
check forced-order-run.sh a-skip-that-nothing-allows case-skips 1 ''
MAY_SKIP=TestForcedOrderTwo CASE=TestForcedOrderTwo COUNT=2 check forced-order-run.sh a-case-that-skipped-every-run case-skips 1 ''
CASE=TestForcedOrderTwo COUNT=3 check forced-order-run.sh a-test-case-repeats '' 0 'TestForcedOrderTwo'
CASE=TestForcedOrderTwo COUNT=3 check forced-order-run.sh a-test-case-passing-fewer-times-than-its-count one-run-short 1 ''
CASE=TestForcedOrderTwo/sub COUNT=3 check forced-order-run.sh a-subtest-case-passing-fewer-times-than-its-count one-run-short 1 ''
CASE=TestForcedOrderTwo/sub COUNT=3 check forced-order-run.sh a-subtest-case-whose-subtest-ran-nowhere no-subtest 1 ''
CASE=TestForcedOrderTwo/sub COUNT=3 check forced-order-run.sh a-subtest-case-whose-subtest-passed-fewer-times-than-its-test subtest-once 1 ''
CASE=TestForcedOrderTwo/sub COUNT=3 check forced-order-run.sh a-subtest-case-whose-subtest-ran-once-with-two-children nested-once 1 ''
CASE=TestForcedOrderTwo/sub COUNT=2 check forced-order-run.sh a-subtest-case-whose-subtest-passed-once-beside-a-sibling-that-passed-twice siblings-once 1 ''
CASE=TestForcedOrderTwo/sub/a COUNT=3 check forced-order-run.sh a-two-level-subtest-case-repeats '' 0 'TestForcedOrderTwo TestForcedOrderTwo/sub TestForcedOrderTwo/sub/a'
CASE=TestForcedOrderTwo/sub/a COUNT=3 check forced-order-run.sh a-two-level-subtest-case-whose-leaf-passed-once deep-once 1 ''
CASE=TestForcedOrderThree/sub COUNT=3 check forced-order-run.sh a-case-that-names-no-listed-test '' 1 ''
grep -qF '(FORCED_ORDER_CASE names TestForcedOrderThree, which no package of the run lists' "$work/forced-order-run.sh-a-case-that-names-no-listed-test.out" || {
  failed=1
  echo "FAIL: forced-order-run.sh: a-case-that-names-no-listed-test: its failure does not name the case" >&2
}
COUNT=3 check forced-order-run.sh a-count-without-a-case '' 2 ''
for count in 0 three '' 03 1000001 9999999999999999999 18446744073709551617 99999999999999999999; do
  CASE=TestForcedOrderTwo/sub COUNT=$count check forced-order-run.sh "a-count-of-${count:-nothing}" '' 2 ''
done
CASE=TestForcedOrderTwo COUNT=1000000 check forced-order-run.sh a-count-at-the-limit-reaches-the-binary '' 1 ''
grep -qF 'stub test2json: -test.count=1000000 is more runs than this stub makes' "$work/forced-order-run.sh-a-count-at-the-limit-reaches-the-binary.out" || {
  failed=1
  echo "FAIL: forced-order-run.sh: a-count-at-the-limit-reaches-the-binary: the runner did not pass -test.count=1000000 on" >&2
}
cases=('' /sub TestForcedOrderTwo/ TestForcedOrderTwo//sub 'TestForcedOrderTwo/^sub$' 'TestForcedOrderTwo/sub|other'
  'TestForcedOrderTwo/^(sub|other)$' 'TestForcedOrderTwo/sub|TestForcedOrderOne' 'TestForcedOrderTwo/su[b/]' 'TestForcedOrderTwo/sub a')
for index in "${!cases[@]}"; do
  CASE=${cases[$index]} check forced-order-run.sh "a-case-that-is-no-test-path-$index" '' 2 ''
done
printf '#!/usr/bin/env bash\nexit 2\n' > "$root/packages/envoy/scripts/go-test-report.sh"
for script in forced-order.sh forced-order-run.sh; do
  check "$script" passes-and-the-report-step-breaks '' 1 ''
  check "$script" fails-and-the-report-step-breaks case-fails 1 ''
done
exit "$failed"
