#!/usr/bin/env bash
set -euo pipefail

scripts=$PWD/packages/envoy/scripts
work=${TEST_TMPDIR:?Bazel sets TEST_TMPDIR}/forced-order-report
rm -rf "$work"
root=$work/src/_main
mkdir -p "$root/packages/envoy/scripts" "$root/packages/envoy/pkg" "$root/module/pkg" "$root/bin" "$work/tmp"
cp "$scripts"/{forced-order.sh,forced-order-run.sh,go-test-report.sh} "$root/packages/envoy/scripts/"
failed=0

cat > "$root/bin/pkg.test" <<'EOF'
#!/usr/bin/env bash
[ "$1" != -test.list ] || printf 'TestForcedOrderOne\nTestForcedOrderTwo\n'
EOF
cat > "$root/bin/test2json" <<'EOF'
#!/usr/bin/env bash
package=$3
pattern=${*: -1}
status=0
for name in TestForcedOrderOne TestForcedOrderTwo; do
  [[ $name =~ $pattern ]] || continue
  result=pass
  [ "$name:${STUB:-}" != TestForcedOrderTwo:case-fails ] || { result=fail status=1; }
  printf '{"Action":"run","Package":"%s","Test":"%s"}\n' "$package" "$name"
  printf '{"Action":"%s","Package":"%s","Test":"%s","Elapsed":0.5}\n' "$result" "$package" "$name"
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
  local args=(module example.com bin bin/test2json - ./pkg)
  [ "$script" != forced-order.sh ] || args=(-binaries bin ./pkg)
  env -u RUNNER_TEMP -u LEGION_DEADLINE_END -u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX -u GO_TEST_TIMEOUT \
    TEST_SRCDIR="$work/src" TEST_TMPDIR="$work/tmp" TEST_TIMEOUT=60 TEST_UNDECLARED_OUTPUTS_DIR="$work/outputs-$script" \
    STUB="$stub" XML_OUTPUT_FILE="$report" \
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
rm -f "$root/packages/envoy/scripts/go-test-report.sh"
printf '#!/usr/bin/env bash\nexit 2\n' > "$root/packages/envoy/scripts/go-test-report.sh"
for script in forced-order.sh forced-order-run.sh; do
  check "$script" passes-and-the-report-step-breaks '' 1 ''
  check "$script" fails-and-the-report-step-breaks case-fails 1 ''
done
exit "$failed"
