#!/usr/bin/env bash
# people-lostwhy.sh LABEL...: named Bazel tests, JOBS at a time (2), and for each that is red everything its log says after the last test, with each line that names an error
bash wipcheck/people-inboxes-bazel.sh //:changelog_fragments_test >/dev/null 2>&1
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" >/dev/null 2>&1; chmod +x "$tools/bazel"; export PATH="$tools:$PATH"
bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m test --build_tests_only --jobs=8 --local_test_jobs="${JOBS:-2}" --keep_going --spawn_strategy=local --runs_per_test="${TIMES:-1}" --test_output=errors --test_summary=terse "$@" >/tmp/why.log 2>&1; rc=$?
grep -E '^//.*(PASSED|FAILED|TIMEOUT|FLAKY|NO STATUS)|^Executed' /tmp/why.log | cut -c1-200
find -L "$TMPDIR/bazel" -path '*testlogs*' -name 'test.log' 2>/dev/null | while read -r l; do
  name=$l; l=$(mktemp); tr -d '\026' <"$name" >"$l"
  tail -n 40 "$l" | grep -qE '^PASS$|^ok ' && ! grep -qE 'cap [0-9]+ s|exit status|Exit' "$l" && continue
  echo "== WHY $name $(wc -l <"$l") lines"
  grep -nE '^ *--- FAIL|cap [0-9]+ s \\(|^panic|DATA RACE|^api: |exit status' "$l" | cut -c1-360 | head -n 40; [ -n "${FULL:-}" ] && grep -niE 'error|fail|panic|fatal|cap [0-9]+ s|leak|still|exit|kill|signal|oom|memory' "$l" | grep -vE -- '--- PASS|=== (RUN|CONT|PAUSE|NAME)|cloned from|"level":"(INFO|WARN|ERROR)"|level=(INFO|WARN|ERROR)|^[0-9]+:time=' | cut -c1-360 | tail -n 30
  echo "-- each red test"; grep -nE '^ *--- FAIL' "$l" | cut -c1-300 | head -40
  for f in $(grep -oE '^ *--- FAIL: [^ ]+' "$l" | awk '{print $3}' | awk '{print length, $0}' | sort -rn | cut -d' ' -f2 | head -6); do echo "-- of $f"; awk -v f="$f" '/^=== (RUN|CONT|NAME|PAUSE)/{on=($3==f)} on && /_test.go:|^        /' "$l" | grep -vE 'cloned from|level=INFO|expert_press_trace_test' | cut -c1-700 | head -25; done
  echo "-- after the last test"; awk '/^(PASS|FAIL)$/{p=1} p' "$l" | cut -c1-700 | head -40
  echo "-- end of it"; grep -vE '^=== |^ *--- PASS' "$l" | tail -n 45 | cut -c1-360
done
echo "LOSTWHY_EXIT $rc"; exit $rc
