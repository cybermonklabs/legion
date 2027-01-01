#!/usr/bin/env bash
# people-inboxes-bazel.sh [--gazelle] LABEL...: the named Bazel tests, all of them even if one fails, with the assertion of each failure; --gazelle also shows what Gazelle would write
set -uo pipefail
printf 'INBOXES_BAZEL_HEAD %s\n' "$(git rev-parse HEAD)"
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh
  tools=$(mktemp -d)
  ci_tools_fetch bazel "$tools/bazel" || exit "$?"
  chmod +x "$tools/bazel"
  export PATH="$tools:$PATH"
fi
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
bad=0
report() { printf 'INBOXES_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
if [ "$1" = --gazelle ]; then
  shift
  "${B[@]}" run --jobs=4 --local_resources=cpu=4 --local_resources=memory=6144 --spawn_strategy=local //:gazelle >/tmp/gz.log 2>&1; report GAZELLE $?
  git diff | head -60; git diff --quiet; report BUILD_FILES_CURRENT $?
fi
"${B[@]}" test --build_tests_only --jobs=8 --local_test_jobs="${JOBS:-3}" --keep_going --spawn_strategy=local --test_output=errors "$@" --test_summary=short >/tmp/bt.log 2>&1; report TEST $?
grep -E '^//.*(PASSED|FAILED|TIMEOUT|FLAKY|NO STATUS)|^INFO: Elapsed|^FAIL|^ERROR|--- FAIL|_test\.go:[0-9]+: |^Executed|^panic' /tmp/bt.log | cut -c1-500 | tail -n 150
find -L "$TMPDIR/bazel" -path '*testlogs*' -name test.log 2>/dev/null | while read -r l; do
  tr -d '\026' <"$l" >/tmp/one.log; grep -qE '^FAIL|^ *--- FAIL|^panic|cap [0-9]+ s [(]|Encountered error during test run' /tmp/one.log || continue
  echo "== RED $l"; grep -nE '^ *--- FAIL|^panic|cap [0-9]+ s [(]|^api: ' /tmp/one.log | cut -c1-400 | head -40; awk '/^(PASS|FAIL)$/{p=1} p' /tmp/one.log | cut -c1-500 | head -15
done
echo "== the slowest tests of each part"
find -L "$TMPDIR/bazel" -path '*testlogs*' -name test.xml 2>/dev/null >/tmp/xmls; python3 -I - <<'PY'
import re, os
for x in open('/tmp/xmls').read().split():
    t = open(x, errors='replace').read(); r = [(float(re.search(r'\btime="([0-9.]+)"', m).group(1)), re.search(r'\bname="([^"]*)"', m).group(1)) for m in re.findall(r'<testcase [^>]*>', t) if 'time="' in m]
    print('EACH', x.split('testlogs/')[-1][:-9], len(r), 'cases |', ', '.join(f'{n} {s:.1f}' for s, n in sorted((i for i in r if '/' not in i[1]), reverse=True)[:8]))
for x in open('/tmp/xmls').read().split():
    for m in re.findall(r'<testcase [^>]*>', open(x, errors='replace').read()):
        n=re.search(r'\bname="([^"]*)"', m); t=re.search(r'\btime="([0-9.]+)"', m)
        if n and t and re.fullmatch(r'TestAFullMember[A-Za-z]*', n.group(1)): print('FULLMEMBER', x.split('testlogs/')[-1][:-9], n.group(1), t.group(1))
PY
"${B[@]}" shutdown
printf 'INBOXES_BAZEL_EXIT %d\n' "$bad"; exit "$bad"
