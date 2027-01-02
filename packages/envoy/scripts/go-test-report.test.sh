#!/usr/bin/env bash
set -euo pipefail

script=packages/envoy/scripts/go-test-report.sh
work=${TEST_TMPDIR:?Bazel sets TEST_TMPDIR}/go-test-report
rm -rf "$work"
mkdir -p "$work"
failed=0

event() {
  jq -nc --arg action "$1" --arg package "$2" --arg test "$3" --arg output "${4:-}" \
    '{Action: $action, Package: $package} + (if $test == "" then {} else {Test: $test} end)
     + (if $action == "output" then {Output: $output} elif $action == "run" then {} else {Elapsed: 1.5} end)'
}
check() {
  local name=$1 want=$2 status=0
  shift 2
  XML_OUTPUT_FILE=$work/$name.xml bash "$script" "$@" > "$work/$name.out" 2>&1 || status=$?
  if [ "$status" = 0 ] && [ ! -s "$work/$name.out" ] && [ "$(cat "$work/$name.xml" 2> /dev/null)" = "$want" ] &&
    [ "$(find "$work" -name "$name.xml*" | wc -l)" = "$([ -z "$want" ] && echo 0 || echo 1)" ]; then
    echo "PASS: $name"
  else
    failed=1
    echo "FAIL: $name: exit $status" >&2
    diff <(printf '%s\n' "$want") "$work/$name.xml" >&2 || true
    find "$work" -name "$name.*" -print -exec cat {} \; >&2
  fi
}

passed=$work/passed.jsonl
{
  event run example.com/a TestOne
  event run example.com/a TestOne/sub
  event output example.com/a TestOne/sub $'fine\n'
  event pass example.com/a TestOne/sub
  event pass example.com/a TestOne
  echo 'forced-order.sh: a line that is no event'
  event pass example.com/a ''
} > "$passed"
first=$'\t<testsuite errors="0" failures="0" skipped="0" tests="2" time="1.5" name="example.com/a.TestOne">
\t\t<testcase classname="a" name="TestOne" time="1.5"></testcase>
\t\t<testcase classname="a" name="TestOne/sub" time="1.5"></testcase>
\t</testsuite>'
check a-pass "<testsuites>
$first
</testsuites>" 0 "$passed"

other=$work/other.jsonl
{
  event run example.com/b TestTwo
  event output example.com/b TestTwo $'first line\n'
  event output example.com/b TestTwo $'a <b> & "c"\x01\xef\xbf\xbe\n'
  event fail example.com/b TestTwo
  event run example.com/b TestThree
  event output example.com/b TestThree $'no server\n'
  event skip example.com/b TestThree
  event run example.com/b TestFour
  event output example.com/b TestFour $'panic\n'
  event run example.com/b TestOne
  event pass example.com/b TestOne
  event fail example.com/b ''
} > "$other"
second=$'\t<testsuite errors="1" failures="0" skipped="0" tests="1" time="0" name="example.com/b.TestFour">
\t\t<testcase classname="b" name="TestFour" time="0"><error message="The test started and did not end">panic
</error></testcase>
\t</testsuite>
\t<testsuite errors="0" failures="0" skipped="0" tests="1" time="1.5" name="example.com/b.TestOne">
\t\t<testcase classname="b" name="TestOne" time="1.5"></testcase>
\t</testsuite>
\t<testsuite errors="0" failures="0" skipped="1" tests="1" time="1.5" name="example.com/b.TestThree">
\t\t<testcase classname="b" name="TestThree" time="1.5"><skipped message="Skipped">no server
</skipped></testcase>
\t</testsuite>
\t<testsuite errors="0" failures="1" skipped="0" tests="1" time="1.5" name="example.com/b.TestTwo">
\t\t<testcase classname="b" name="TestTwo" time="1.5"><failure message="Failed">first line
a &lt;b&gt; &amp; &quot;c&quot;\xef\xbf\xbd\xef\xbf\xbd
</failure></testcase>
\t</testsuite>'
check two-files-one-failed "<testsuites>
$first
$second
</testsuites>" 1 "$passed" "$other"

check a-failure-no-test-explains '' 1 "$passed"
{
  event run example.com/c TestSkipped
  event skip example.com/c TestSkipped
} > "$work/skipped.jsonl"
check a-failure-beside-a-skip '' 1 "$passed" "$work/skipped.jsonl"
event pass example.com/a '' > "$work/none.jsonl"
check a-run-of-no-test '' 0 "$work/none.jsonl"

repeated=$work/repeated.jsonl
printf '%s\n' \
  '{"Action":"run","Package":"example.com/r","Test":"TestAgain"}' \
  '{"Action":"output","Package":"example.com/r","Test":"TestAgain","Output":"run 1\n"}' \
  '{"Action":"fail","Package":"example.com/r","Test":"TestAgain","Elapsed":2.5}' \
  '{"Action":"run","Package":"example.com/r","Test":"TestAgain"}' \
  '{"Action":"pass","Package":"example.com/r","Test":"TestAgain","Elapsed":0.5}' \
  '{"Action":"run","Package":"example.com/r","Test":"TestCut"}' \
  '{"Action":"pass","Package":"example.com/r","Test":"TestCut","Elapsed":0.5}' \
  '{"Action":"run","Package":"example.com/r","Test":"TestCut"}' \
  '{"Action":"output","Package":"example.com/r","Test":"TestCut","Output":"panic\n"}' \
  '{"Action":"fail","Package":"example.com/r"}' > "$repeated"
check runs-of-one-test-where-an-earlier-run-failed-or-the-last-did-not-end $'<testsuites>
\t<testsuite errors="0" failures="1" skipped="0" tests="1" time="2.5" name="example.com/r.TestAgain">
\t\t<testcase classname="r" name="TestAgain" time="2.5"><failure message="Failed">run 1
</failure></testcase>
\t</testsuite>
\t<testsuite errors="1" failures="0" skipped="0" tests="1" time="0.5" name="example.com/r.TestCut">
\t\t<testcase classname="r" name="TestCut" time="0.5"><error message="The test started and did not end">panic
</error></testcase>
\t</testsuite>
</testsuites>' 1 "$repeated"

skipped_once=$work/skipped-once.jsonl
printf '%s\n' \
  '{"Action":"run","Package":"example.com/s","Test":"TestSkipOnce"}' \
  '{"Action":"output","Package":"example.com/s","Test":"TestSkipOnce","Output":"no server in run 1\n"}' \
  '{"Action":"skip","Package":"example.com/s","Test":"TestSkipOnce","Elapsed":1.5}' \
  '{"Action":"run","Package":"example.com/s","Test":"TestSkipOnce"}' \
  '{"Action":"pass","Package":"example.com/s","Test":"TestSkipOnce","Elapsed":0.5}' \
  '{"Action":"pass","Package":"example.com/s","Elapsed":2}' > "$skipped_once"
check runs-of-one-test-where-an-earlier-run-skipped-and-the-last-passed $'<testsuites>
\t<testsuite errors="0" failures="0" skipped="1" tests="1" time="1.5" name="example.com/s.TestSkipOnce">
\t\t<testcase classname="s" name="TestSkipOnce" time="1.5"><skipped message="Skipped">no server in run 1
</skipped></testcase>
\t</testsuite>
</testsuites>' 0 "$skipped_once"

cut_parent=$work/cut-parent.jsonl
printf '%s\n' \
  '{"Action":"run","Package":"example.com/p","Test":"TestParent"}' \
  '{"Action":"run","Package":"example.com/p","Test":"TestParent/sub"}' \
  '{"Action":"pass","Package":"example.com/p","Test":"TestParent/sub","Elapsed":2}' \
  '{"Action":"output","Package":"example.com/p","Test":"TestParent","Output":"panic\n"}' \
  '{"Action":"fail","Package":"example.com/p"}' > "$cut_parent"
check a-suite-takes-the-time-of-its-longest-case $'<testsuites>
\t<testsuite errors="1" failures="0" skipped="0" tests="2" time="2" name="example.com/p.TestParent">
\t\t<testcase classname="p" name="TestParent" time="0"><error message="The test started and did not end">panic
</error></testcase>
\t\t<testcase classname="p" name="TestParent/sub" time="2"></testcase>
\t</testsuite>
</testsuites>' 1 "$cut_parent"

if env -u XML_OUTPUT_FILE bash "$script" 0 "$passed" > "$work/unset.out" 2>&1 && [ ! -s "$work/unset.out" ]; then
  echo 'PASS: a run outside Bazel writes no report'
else
  echo 'FAIL: a run outside Bazel' >&2
  cat "$work/unset.out" >&2
  failed=1
fi
if XML_OUTPUT_FILE=$work/usage.xml bash "$script" 0 > "$work/usage.out" 2>&1; then
  echo 'FAIL: a call that names no events passed' >&2
  failed=1
else
  echo 'PASS: a call that names no events is refused'
fi
exit "$failed"
