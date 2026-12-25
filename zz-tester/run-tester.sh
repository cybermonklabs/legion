# Tester throwaway (INFRA-7548), sourced by issue-list-run.sh's scale-tests mode in a never-merged
# probe commit: for each zz-tester/<pkg>.re it builds that package's test binary at this tree and
# runs the tests the regexp names against the Job's own Postgres; for cmd with zz-tester/cmd.base
# it also builds envoy-dispatch at ISSUE_LIST_BASE_COMMIT and names it in DISPATCH_BASE_SERVER.
run_tester() {
  set +e
  local z=$src/zz-tester pkg rel re rc fails passes skips b env_extra
  local failed=() skipped=() mismatched=() rows=()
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
  for pkg in store api cmd; do
    [ -f "$z/$pkg.re" ] || continue
    re=$(tr -d '\n' <"$z/$pkg.re")
    case $pkg in
      api) rel=packages/envoy/internal/dispatch/api ;;
      store) rel=packages/envoy/internal/dispatch/store ;;
      cmd) rel=packages/envoy/cmd/dispatch ;;
    esac
    env_extra=(DISPATCH_TEST_DATABASE_URL="$test_db" DISPATCH_API_ISSUE_LIST_CORPORA=1 DISPATCH_ISSUE_LIST_SCALE_TESTS=1)
    if [ "$pkg" = cmd ] && [ -f "$z/cmd.base" ]; then
      b=$work/testerbase
      fetch_commit "$base_commit"
      export_base "$b"
      if logged tester-base-build env GOWORK=off go -C "$b/packages/envoy" build -o "$b/envoy-dispatch" ./cmd/dispatch; then
        env_extra+=(DISPATCH_BASE_SERVER="$b/envoy-dispatch")
        printf 'base_server_sha256=%s\n' "$(sha256sum "$b/envoy-dispatch" | awk '{ print $1 }')" >>"$out/tester-tree.txt"
        upload "$out/tester-tree.txt"
      else
        upload "$out/tester-base-build.log"
        failed+=("base-build")
      fi
    fi
    if ! (cd -- "$src/packages/envoy" && GOWORK=off go test -c -o "$work/bin/$pkg.test" "./${rel#packages/envoy/}/") >"$out/$pkg.build.log" 2>&1; then
      upload "$out/$pkg.build.log"
      failed+=("$pkg-build")
      rows+=("| $pkg | build failed | - | - |")
      continue
    fi
    rc=0
    (cd -- "$src/$rel" && env "${env_extra[@]}" "$work/bin/$pkg.test" -test.count=1 -test.v -test.timeout=3h -test.run "$re") >"$out/$pkg.test.log" 2>&1 || rc=$?
    upload "$out/$pkg.test.log"
    passes=$(grep -cE '^--- PASS: ' "$out/$pkg.test.log")
    fails=$(grep -cE '^--- FAIL: ' "$out/$pkg.test.log")
    skips=$(grep -cE '^--- SKIP: ' "$out/$pkg.test.log")
    grep -E '^--- (FAIL|SKIP): ' "$out/$pkg.test.log" | sed "s/^/$pkg /" >>"$verdicts"
    ((rc == 0)) || failed+=("$pkg(exit $rc)")
    rows+=("| $pkg | exit $rc | $passes PASS, $fails FAIL, $skips SKIP | $(grep -cE '^(panic:|FAIL\s)' "$out/$pkg.test.log") panic/FAIL lines |")
  done
  {
    printf '# tester run %s\n\n' "$run"
    sed 's/^/    /' "$out/tester-tree.txt"
    printf '\n| Package | Result | Top-level tests | Other |\n| --- | --- | --- | --- |\n'
    printf '%s\n' "${rows[@]}"
    printf '\nFailed or skipped top-level tests:\n\n```\n'
    cat -- "$verdicts"
    printf '```\n'
  } >"$out/tester.md"
  upload "$out/tester.md" "$verdicts"
  printf '\n========== tester ==========\n' >&2
  cat -- "$out/tester.md" >&2
  finish_tests tester.md ""
}
