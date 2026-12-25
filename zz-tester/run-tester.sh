run_tester() {
  set +e
  verdicts=$out/verdicts.tsv
  : >"$verdicts"
  {
    printf 'head=%s\nbase=%s\n' "$head_commit" "$base_commit"
    git -C "$src" log -1 --format='commit %H%n%s'
    git -C "$src" ls-files zz-tester
  } >"$out/tester-tree.txt"
  upload "$out/tester-tree.txt"
  start_test_pg
  mkdir -p -- "$work/bin"
  if ! (cd -- "$src/packages/envoy" && GOWORK=off go test -c -o "$work/bin/api.test" ./internal/dispatch/api/) >"$out/api.build.log" 2>&1; then
    upload "$out/api.build.log"
    finish 3 "api test binary build failed (api.build.log)"
  fi
  local rc=0
  (cd -- "$src/packages/envoy/internal/dispatch/api" && DISPATCH_TEST_DATABASE_URL="$test_db" DISPATCH_API_ISSUE_LIST_CORPORA= \
    ZZ_BROKEN_LINE_OUT="$out/broken.log" "$work/bin/api.test" -test.count=1 -test.v -test.timeout=15m \
    -test.run '^TestZZTesterEmitBrokenStreamLine$') >"$out/api.test.log" 2>&1 || rc=$?
  upload "$out/api.test.log" "$out/broken.log"
  if ((rc != 0)) || [ ! -s "$out/broken.log" ]; then
    finish 3 "broken-line emitter failed (rc=$rc)"
  fi
  if ! (cd -- "$src/packages/envoy" && GOWORK=off go build -o "$work/bin/loadgen" ./loadtest) >"$out/loadgen.build.log" 2>&1; then
    upload "$out/loadgen.build.log"
    finish 3 "loadgen build failed (loadgen.build.log)"
  fi
  local il_rc=0 j_rc=0
  "$work/bin/loadgen" accesslog -log "$out/broken.log" -issue-list >"$out/judge-issue-list.md" 2>&1 || il_rc=$?
  "$work/bin/loadgen" accesslog -log "$out/broken.log" -judge >"$out/judge-route.md" 2>&1 || j_rc=$?
  upload "$out/loadgen.build.log" "$out/judge-issue-list.md" "$out/judge-route.md"
  local v1_row five_xx
  v1_row=$(grep -m1 -E '^\| `GET /api/v1/issues` \|' "$out/judge-issue-list.md")
  five_xx=$(printf '%s\n' "$v1_row" | awk -F'|' '{gsub(/ /,"",$11); print $11}')
  {
    printf '# tester accounting run %s\n\n' "$run"
    printf 'emitted line:\n```\n'
    cat -- "$out/broken.log"
    printf '```\n\nissue-list report (exit %s):\n' "$il_rc"
    printf 'v1_row=%s\n5xx=%s\n\n' "$v1_row" "$five_xx"
    printf 'route judge (exit %s):\n```\n' "$j_rc"
    cat -- "$out/judge-route.md"
    printf '```\n'
  } >"$out/tester.md"
  upload "$out/tester.md"
  cat -- "$out/tester.md" >&2
  if [ "$il_rc" -eq 0 ] && [ "$five_xx" = "1" ] && [ "$j_rc" -ne 0 ]; then
    finish 0 "actual early-end line counted 5xx=1 and failed route judge"
  fi
  finish 3 "early-end line NOT counted as 5xx=1 (il_rc=$il_rc 5xx=$five_xx j_rc=$j_rc)"
}
