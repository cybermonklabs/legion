#!/usr/bin/env bash
# Builds and runs the v-session-park compatibility trial of INFRA-3570.
#   trial.sh daemon LABEL COMMIT DIR FILES [PATCH...]    build the trial binary at COMMIT (FILES: full or common)
#   trial.sh dispatch LABEL COMMIT DIR [PATCH...]        build Dispatch at COMMIT
#   trial.sh run LABEL DAEMON DISPATCH EXPECT PARTS TESTS
#        run the DAEMON trial binary against the DISPATCH build and judge it
#        (EXPECT: all-ok, record, or fault:PART:REGEX)
#   trial.sh fixture LABEL COMMIT DIR PART EXPECT MODULE PKG TESTS [PATCH...]
#        run the named package tests of packages/MODULE/PKG at COMMIT (with PATCH applied) as one part
#        (EXPECT: ok, the tests run and pass; or fault, a named test fails)
#   trial.sh verdict LABEL...                            fail unless each LABEL was judged PASS
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

checkout() {
  local label=$1 commit=$2 dir=$3
  shift 3
  if [[ ! -d $dir ]]; then
    git worktree add --detach "$dir" "$commit"
    for patch in "$@"; do
      git -C "$dir" apply "$patch"
    done
  fi
  [[ $(git -C "$dir" rev-parse HEAD) == "$commit" ]]
  mkdir -p "$EVIDENCE/builds"
  git -C "$dir" diff > "$EVIDENCE/builds/$label.planted.diff"
}

digest() {
  local label=$1 kind=$2 commit=$3 file=$4
  shift 4
  printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$label" "$kind" "$commit" "$(sha256sum "$file" | cut -d' ' -f1)" "${*:-unchanged}" "$(date -u +%FT%TZ)" \
    | tee -a "$EVIDENCE/binaries.tsv"
}

command=$1
shift
case $command in
daemon)
  label=$1 commit=$2 dir=$3 files=$4
  shift 4
  checkout "$label" "$commit" "$dir" "$@"
  cp "$here/vsession_park_trial_test.go" "$here/vsession_park_trial_parts_test.go" "$here/vsession_park_trial_tree_test.go" "$here/vsession_park_trial_disconnect_test.go" "$here/vsession_park_trial_second_daemon_test.go" "$dir/packages/daemon/internal/daemon/"
  if [[ $files == full ]]; then
    cp "$here/vsession_park_trial_controller_test.go" "$here/vsession_park_trial_controller_undo_test.go" "$dir/packages/daemon/internal/daemon/"
  fi
  mkdir -p "$BIN" "$dir/packages/dispatch/web/dist"
  (cd "$dir/packages/daemon" && go test -c -trimpath -tags vsessionparktrial -o "$BIN/$label.test" ./internal/daemon)
  printf '%s\n' "$dir" > "$BIN/$label.dir"
  digest "$label" daemon-trial-binary "$commit" "$BIN/$label.test" "$@"
  ;;
dispatch)
  label=$1 commit=$2 dir=$3
  shift 3
  checkout "$label" "$commit" "$dir" "$@"
  mkdir -p "$BIN" "$dir/packages/dispatch/web/dist"
  (cd "$dir/packages/envoy" && go build -trimpath -tags testhooks -o "$BIN/$label" ./cmd/dispatch)
  printf '%s\n' "$dir" > "$BIN/$label.dir"
  digest "$label" dispatch "$commit" "$BIN/$label" "$@"
  ;;
run)
  label=$1 daemon=$2 board=$3 expect=$4 parts=$5 tests=$6
  out="$EVIDENCE/$label"
  mkdir -p "$out"
  dir=$(<"$BIN/$daemon.dir")
  printf 'daemon\t%s\t%s\ndispatch\t%s\t%s\n' "$daemon" "$(git -C "$dir" rev-parse HEAD)" "$board" "$(git -C "$(<"$BIN/$board.dir")" rev-parse HEAD)" > "$out/pair.tsv"
  status=0
  (cd "$dir/packages/daemon/internal/daemon" &&
    PARK_TRIAL_EVIDENCE="$out" PARK_TRIAL_LABEL="$label" PARK_TRIAL_PARTS="$parts" \
      PARK_TRIAL_DAEMON_REVISION="$(git -C "$dir" rev-parse HEAD)" \
      PARK_TRIAL_DISPATCH_BINARY="$BIN/$board" PARK_TRIAL_DISPATCH_ROOT="$(<"$BIN/$board.dir")" \
      "$BIN/$daemon.test" -test.run "$tests" -test.v -test.timeout 25m -test.count 1) \
    > "$out/test.log" 2>&1 || status=$?
  printf 'exit %s\n' "$status" > "$out/exit.txt"
  touch "$out/summary.tsv"
  awk '/"message":"dispatch: request"/ {
      m = $0; sub(/.*"method":"/, "", m); sub(/".*/, "", m)
      r = $0; sub(/.*"route":"/, "", r); sub(/".*/, "", r)
      p = $0; sub(/.*"path":"/, "", p); sub(/".*/, "", p)
      s = $0; sub(/.*"status":/, "", s); sub(/[,}].*/, "", s)
      u = $0; sub(/.*"user_agent":"/, "", u); sub(/".*/, "", u)
      if (r == "unmatched") r = "unmatched:" p
      if (s + 0 >= 400 && u ~ /legion-daemon/) { n[m "\t" s "\t" r]++; last[m "\t" s "\t" r] = p }
    }
    END { for (k in n) printf "%s\t%d\t%s\n", k, n[k], last[k] }' "$out"/copies/*dispatch*.log 2>/dev/null | sort > "$out/failed-calls.txt" || true
  awk '/"level":"(WARN|ERROR)"/ && /NOT_FOUND|no route|answers 4[0-9][0-9]|"status":[45][0-9][0-9]/' "$out"/copies/*daemon*.log 2>/dev/null |
    cut -c1-600 | sort -u > "$out/daemon-call-warnings.txt" || true
  if [[ $expect == record ]]; then
    printf '%s\t%s\t%s\trecorded %s failed calls (method, status, route, count, last path), test exit %s: %s\n' "$label" "$expect" "$([[ $status == 0 ]] && echo PASS || echo FAIL)" "$(wc -l < "$out/failed-calls.txt")" "$status" \
      "$(awk -F'\t' '{printf "%s%s %s %s x%s", (NR>1 ? "; " : ""), $1, $3, $2, $4}' "$out/failed-calls.txt")" | tee -a "$EVIDENCE/verdicts.tsv"
    exit 0
  fi
  verdict=$(awk -F'\t' -v expect="$expect" -v parts="$parts" '
    { verdict[$1] = $2; summary[$1] = $4 }
    END {
      n = split(parts, want, ",")
      target = ""; pattern = ""
      if (expect ~ /^fault:/) { rest = substr(expect, 7); i = index(rest, ":"); target = substr(rest, 1, i - 1); pattern = substr(rest, i + 1) }
      bad = ""
      for (i = 1; i <= n; i++) {
        part = want[i]
        if (!(part in verdict)) { bad = bad " " part "=missing"; continue }
        if (part == target) {
          if (verdict[part] != "FAULT" || summary[part] !~ pattern) bad = bad " " part "=" verdict[part] "(want FAULT: " pattern ")"
        } else if (verdict[part] != "OK") {
          bad = bad " " part "=" verdict[part]
        }
      }
      if (bad == "") print "PASS\t" ((target == "") ? "every part OK" : "detected: " summary[target])
      else print "FAIL\t" bad
    }' "$out/summary.tsv")
  printf '%s\t%s\t%s\n' "$label" "$expect" "$verdict" | tee -a "$EVIDENCE/verdicts.tsv"
  ;;
fixture)
  label=$1 commit=$2 dir=$3 part=$4 expect=$5 module=$6 pkg=$7 tests=$8
  shift 8
  checkout "$label" "$commit" "$dir" "$@"
  out="$EVIDENCE/$label"
  mkdir -p "$out" "$dir/packages/dispatch/web/dist"
  printf 'fixture\t%s\t%s\t%s/%s\t%s\n' "$label" "$(git -C "$dir" rev-parse HEAD)" "$module" "$pkg" "$tests" > "$out/pair.tsv"
  status=0
  (cd "$dir/packages/$module" && DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN \
    go test -count=1 -trimpath ${FIXTURE_TAGS:+-tags "$FIXTURE_TAGS"} -timeout 25m -run "$tests" -v "./$pkg") > "$out/test.log" 2>&1 || status=$?
  printf 'exit %s\n' "$status" > "$out/exit.txt"
  results=$(awk '/^--- (PASS|FAIL|SKIP): / { printf "%s%s %s", (n++ ? "; " : ""), $2, $3 }' "$out/test.log")
  failed=$(awk '/^--- FAIL: / { n++ } END { print n + 0 }' "$out/test.log")
  passed=$(awk '/^--- PASS: / { n++ } END { print n + 0 }' "$out/test.log")
  skipped=$(awk '/^--- SKIP: / { n++ } END { print n + 0 }' "$out/test.log")
  # The detecting line: the line the last patch's Expect text describes, else the first test line that
  # says what it wanted, else the first test line.
  expect_re=""
  if [[ $# -gt 0 ]]; then
    expect_re=$(awk 'NR <= 5 && /^Expect: / { sub(/^Expect: /, ""); print; exit }' "${!#}")
  fi
  first=""
  if [[ -n $expect_re ]]; then
    first=$(awk -v re="$expect_re" '/_test\.go:[0-9]+: / && $0 ~ re { sub(/^[ \t]+/, ""); print substr($0, 1, 500); exit }' "$out/test.log" 2>/dev/null || true)
  fi
  [[ -n $first ]] || first=$(awk '/_test\.go:[0-9]+: / && /[Ww]ant|OBSERVED|got / { sub(/^[ \t]+/, ""); print substr($0, 1, 500); exit }' "$out/test.log")
  [[ -n $first ]] || first=$(awk '/_test\.go:[0-9]+: / { sub(/^[ \t]+/, ""); print substr($0, 1, 500); exit }' "$out/test.log")
  built=$(awk '/\[build failed\]|\[setup failed\]|^# / { bad = 1 } END { print bad ? "no" : "yes" }' "$out/test.log")
  if [[ $expect == ok ]]; then
    if [[ $status == 0 && $passed -gt 0 && $failed == 0 && $skipped == 0 ]]; then
      part_verdict=OK summary="at $(git -C "$dir" rev-parse --short=12 HEAD) the package tests $tests in packages/$module/$pkg pass: $results"
    else
      part_verdict=ERROR summary="test exit $status, built $built, results: ${results:-none}; first failure: ${first:-none}"
    fi
  else
    if [[ $status != 0 && $failed -gt 0 && $built == yes ]]; then
      part_verdict=FAULT summary="detected: ${first:-a named test failed} (results: $results)"
    else
      part_verdict=ERROR summary="the planted fault went undetected: test exit $status, built $built, results: ${results:-none}"
    fi
  fi
  printf '%s\t%s\t%s\t%s\n' "$part" "$part_verdict" "$label" "$summary" > "$out/summary.tsv"
  want=$([[ $expect == ok ]] && echo OK || echo FAULT)
  printf '%s\t%s\t%s\t%s\n' "$label" "$expect:$part" "$([[ $part_verdict == "$want" ]] && echo PASS || echo FAIL)" "$summary" | tee -a "$EVIDENCE/verdicts.tsv"
  ;;
verdict)
  failed=0
  for label in "$@"; do
    awk -F'\t' '{ printf "%s %s %s: %s\n", $3, $1, $2, $4 }' "$EVIDENCE/$label/summary.tsv" 2>/dev/null || true
    if ! awk -F'\t' -v label="$label" '$1 == label && $3 == "PASS" { found = 1 } END { exit !found }' "$EVIDENCE/verdicts.tsv"; then
      printf 'FAIL %s: no PASS verdict\n' "$label"
      failed=1
    fi
  done
  exit "$failed"
  ;;
*)
  printf 'unknown command %s\n' "$command" >&2
  exit 2
  ;;
esac
