# The negative control's verdict of scripts/e2e/dispatch-spec-job.sh --expect-fail, run by jq in
# the pod that runs that script, never in the Job: `jq -c --arg re <regex> -f <this file>` over the
# rows that script reads out of the JSON report, one object a row with its title, place, project,
# outcome, the status of its last result, how many results it has, whether one was interrupted and
# the first error of its last result. It answers one object a row: {row, held, failed, why}.
#
# Each row's verdict comes from its outcome, the status of its last result and that result's first
# error. The error is matched and printed without CSI sequences or any other control character but
# a tab and a line feed: the tested commit writes the report. An assertion's message opens with the
# matcher's line, `expect(<receiver>)…`, after `Error: `, or, where the assertion names a message of
# its own, with `Error: <that message>`, a blank line and the matcher's line; `expect.poll` puts
# that message in front a second time, so it may stand again, alone, before the matcher's line. An
# assertion of a locator or a page retries until its timeout, and Playwright reports an error that
# ends the wait, a crashed or closed page or a box never found, as that assertion failing with the
# same first lines; it writes `Timeout: <n>ms` after the matcher's line only where the wait ran out,
# and the error as an `Error: ` line. So such an assertion counts only with that Timeout line and no
# Error line after the matcher's line. A result that timed out or was interrupted after a soft
# assertion failed does not count either.
def shown: gsub("\u001b\\[[0-9;?]*[ -/]*[@-~]"; "") | gsub("[\\x00-\\x08\\x0b-\\x1f\\x7f]"; "");
def first_line: split("\n")[0];
def matcher: split("\n") as $l | split("\n\n") as $p
  | if ($l[0] | test("^(Error: )?expect\\(")) then [$l[0], $l[1:]]
    elif ($l[0] | startswith("Error: ")) then
      ($p[0] | ltrimstr("Error: ")) as $named
      | ([range(1; $p | length) | select($p[.] | startswith("expect("))] | first) as $at
      | if $at != null and ($p[1:$at] | all(. == $named)) then
          ($p[$at:] | join("\n\n") | split("\n")) as $m | [$m[0], $m[1:]]
        else null end
    else null end;
[.[] | "[\(.project)] \(.at) \(.title)" as $row | (.error | if . == null then null else shown end) as $e
  | ($e | if . == null then null else matcher end) as $m
  | (($m // [""])[0] | test("^(Error: )?expect\\((locator|page)\\)")) as $waits
  | (($m // [null, []])[1] | map(select(startswith("Error: "))) | first) as $ended
  | (($m // [null, []])[1] | map(select(test("^Timeout: +[0-9]+ms$"))) | first) as $timeout
  | if .ran == 0 then {held: false, why: "did not run"}
    elif .interrupted then {held: false, why: "was interrupted"}
    elif .outcome == "flaky" then {held: false, why: "was flaky"}
    elif .outcome == "skipped" then {held: false, why: "was skipped"}
    elif .outcome == "expected" then {held: true, why: "passed"}
    elif .outcome != "unexpected" then {held: false, why: "has the outcome \(.outcome)"}
    elif .status != "failed" then {held: false, why: "failed, and its last result ended \(.status), not failed"}
    elif $e == null then {held: false, why: "failed with no error in the report"}
    elif $m == null then {held: false, why: "failed first at no assertion: \($e | first_line)"}
    elif ($e | first_line | test($re) | not) then {held: false, why: "failed first at an assertion whose first line the regex does not match: \($e | first_line)"}
    elif $waits and $ended != null then {held: false, why: "failed first at an assertion that ended on an error, not on the value it waited for: \($ended)"}
    elif $waits and $timeout == null then {held: false, why: "failed first at an assertion of a locator or page that ended before its timeout: \($e | first_line)"}
    else {held: true, failed: true, why: "failed first at an assertion the regex matches\(if $waits then ", having waited out its timeout (\($timeout))" else "" end): \($e | first_line)"}
    end
  | {row: $row, held, failed: (.failed // false), why}]
