#!/usr/bin/env bash
# airlock-mutants.test.sh: what airlock-mutants.sh counts for a mutant held to the tests it names,
# run against a fixture tree and a stand-in `go`, so no real package, database or model is used.
# The fixture holds the real .github/scripts/go-test.sh and go-test.jq, which every go test of the
# script runs under, and the real gotestsum runs the stand-in go, as a CI run would.
#
# The real script is copied into a fixture packages/envoy that holds internal/cipher/requests's
# fixture.go and three requests-* mutants of it, beside the model's and the Go mutants' fixtures
# below. The stand-in go answers `go test -run '^(<Test>)$'` from the copy it
# runs in: TestFixtureEnds passes while fixture.go says ENDS=yes and fails once a patch made it say
# ENDS=no, and every named test fails when BROKER_TEST_DATABASE_URL names port 1, as a real test
# does when its database refuses the connection. It holds the script to:
#   - a mutant its named test catches, on a database that answers, is PASS and the run exits 0;
#   - the same mutant on a database that refuses connections is UNKNOWN ("its named tests fail
#     without the mutant") and the run exits 3, since the failure is the database's and not the
#     mutant's: the named tests are run on the unpatched copy first and must pass there;
#   - a mutant its named test does not catch is FAIL and the run exits 1, so the first run on the
#     unpatched copy hides no hole;
#   - with no database, the mutant is UNKNOWN and the run exits 3; with --skip-database-mutants it
#     is SKIPPED, and a run in which no mutant ran at all still exits 3, as UNKNOWN;
#   - a model mutant (lean-*) whose `lake build` fails in Airlock/Proofs.lean is PASS and names
#     the theorem the error's line is in, and one whose build fails in another file is FAIL and
#     the run exits 1, since a mutant that does not build is no proof that no longer holds. The
#     fixture holds a Lean project of two files and a stand-in `lake` that fails where the
#     mutated Model.lean's BREAKS line says.
#   - a mutant whose named test hangs is caught at the -timeout the script gives the run: go
#     test's alarm panics, naming each test it was running, and prints no `--- FAIL:` line for
#     it, so a run read by those lines alone would take that test for one that passed. The
#     stand-in go answers such a run with that panic, and writes every -timeout it was given to
#     $TMPDIR/timeouts, so the case holds both the catch and the two bounds: 60s for the
#     unpatched run, which has no time of its own to read, and 65s for the mutant's, half a
#     minute (the margin of internal/testwait's waits) above five times the 7 s the stand-in's
#     tests take.
#   - each go test keeps its test2json events in a file of its own under the RUNNER_TEMP the run
#     is given, named for the mutant and for which of its runs wrote it, so that a CI job's
#     "Upload the go test events" step keeps them: the two runs of a requests mutant leave
#     airlock-mutants-<mutant>.baseline.jsonl and airlock-mutants-<mutant>.jsonl there.
#   - a Go mutant (go-*) the comparison fuzz test fails on, the two sides disagreeing, is PASS;
#     one whose comparison testprereq.Require failed for want of the model (its prerequisite line,
#     then `--- FAIL: FuzzAirlock`, before any case reached the model) is UNKNOWN, not caught, and
#     the run exits 3; and a model mutant whose build passes and writes no executable model is
#     UNKNOWN and the run exits 3, since neither compared a case. A Go mutant whose comparison
#     fails in the model itself (`start lean model …`, then `--- FAIL: FuzzAirlock`) is UNKNOWN and
#     the run exits 3, since that model is this checkout's own, while a model mutant whose mutated
#     model fails to answer a case (`read from model: EOF`) is PASS, since that model is the
#     mutant. The stand-in go answers `-run FuzzAirlock` from the copy's
#     internal/cipher/proxyrules/fixture.go and lean/Airlock/Model.lean, and the fixture holds an
#     executable stand-in model, which the stand-in lake removes from a copy whose Model.lean says
#     BREAKS=noprogram.
set -uo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fx="$work/repo"
envoy="$fx/packages/envoy"
mkdir -p "$envoy/scripts" "$envoy/internal/cipher/requests/testdata/mutants" "$work/bin" "$fx/.github/scripts"
cp "$script_dir/airlock-mutants.sh" "$envoy/scripts/"
# The real runner every go test of the script goes through, and the jsonfile reader it ends with,
# so the fixture run takes the same path a CI run takes; gotestsum is the real one, which runs the
# stand-in go below.
cp "$script_dir/../../../.github/scripts/go-test.sh" "$script_dir/../../../.github/scripts/go-test.jq" "$fx/.github/scripts/"
printf 'package requests\n\n// ENDS=yes\n' >"$envoy/internal/cipher/requests/fixture.go"

# fixture_mutant <package> <name> <header> <old line> <new line>: a patch of
# internal/cipher/<package>/fixture.go, which holds `package <package>`, a blank line and
# <old line>, that writes <new line> in its place, kept as <name>.patch in that package's
# testdata/mutants under <header>.
fixture_mutant() {
	cat >"$envoy/internal/cipher/$1/testdata/mutants/$2.patch" <<EOF
$3

--- a/packages/envoy/internal/cipher/$1/fixture.go
+++ b/packages/envoy/internal/cipher/$1/fixture.go
@@ -1,3 +1,3 @@
 package $1
 
-$4
+$5
EOF
}
mutant() { # <name> <the line its patch writes in place of "// ENDS=yes"> <the test it names>
	fixture_mutant requests "$1" "# $1: a fixture mutant."$'\n'"# must fail: $3" '// ENDS=yes' "$2"
}

lean="$envoy/internal/cipher/proxyrules/lean"
mkdir -p "$lean/Airlock" "$lean/.lake/build/bin" "$envoy/internal/cipher/proxyrules/testdata/mutants"
printf -- '-- BREAKS=none\n' >"$lean/Airlock/Model.lean"
printf 'theorem fixture_one : True := trivial\n\ntheorem fixture_two : True := by\n  trivial\n' >"$lean/Airlock/Proofs.lean"
# The model a Go mutant is compared against and a model mutant's build leaves behind: the script
# requires an executable one, and the stand-in go never starts it.
printf '#!/bin/sh\nexit 0\n' >"$lean/.lake/build/bin/airlock-model"
chmod +x "$lean/.lake/build/bin/airlock-model"
lean_mutant() { # <name> <what the mutated Model.lean's BREAKS line says>
	cat >"$envoy/internal/cipher/proxyrules/testdata/mutants/$1.patch" <<EOF
# $1: a fixture model mutant.

--- a/packages/envoy/internal/cipher/proxyrules/lean/Airlock/Model.lean
+++ b/packages/envoy/internal/cipher/proxyrules/lean/Airlock/Model.lean
@@ -1 +1 @@
--- BREAKS=none
+-- BREAKS=$2
EOF
}
lean_mutant lean-fixture-proof proof
lean_mutant lean-fixture-model model
lean_mutant lean-fixture-no-program noprogram
lean_mutant lean-fixture-no-answer noanswer

printf 'package proxyrules\n\n// MODEL=agrees\n' >"$envoy/internal/cipher/proxyrules/fixture.go"
go_mutant() { # <name> <the line its patch writes in place of "// MODEL=agrees">
	fixture_mutant proxyrules "$1" "# $1: a fixture Go mutant." '// MODEL=agrees' "$2"
}
go_mutant go-fixture-disagrees '// MODEL=disagrees'
go_mutant go-fixture-prerequisite '// MODEL=unset'
go_mutant go-fixture-model-fails '// MODEL=fails'

cat >"$work/bin/lake" <<'EOF'
#!/usr/bin/env bash
# The stand-in lake: `lake build` in the copy's Lean project fails where Model.lean's BREAKS line
# says, as a real build fails in a proof or in the model, and an error names the line it is on.
# BREAKS=noprogram builds and leaves no airlock-model behind, as a build that wrote none would.
[ "$1" = build ] || { echo "stand-in lake: only lake build is answered, not $*" >&2; exit 2; }
case "$(cat Airlock/Model.lean)" in
*BREAKS=proof*) echo "error: Airlock/Proofs.lean:4:2: unsolved goals"; exit 1 ;;
*BREAKS=model*) echo "error: Airlock/Model.lean:1:0: unknown identifier"; exit 1 ;;
*BREAKS=noprogram*) rm -f .lake/build/bin/airlock-model ;;
esac
EOF
chmod +x "$work/bin/lake"
mutant requests-fixture-caught '// ENDS=no' TestFixtureEnds
mutant requests-fixture-missed '// ENDS=yes, said again' TestFixtureEnds
mutant requests-fixture-hangs '// ENDS=hang' TestFixtureEnds

cat >"$work/bin/go" <<'EOF'
#!/usr/bin/env bash
# The stand-in go: gotestsum runs it as `go test -json ... -run '^(<Test>|...)$' <package>`, so it
# answers that run's test2json events, read from fixture.go. gotestsum's standard-verbose format
# prints each Output line as it stands, which is where airlock-mutants.sh reads its `=== RUN`,
# `--- PASS` and `--- FAIL` lines. A fixture that says ENDS=hang answers with the panic go test's
# alarm dies in, as a test that outlasts its -timeout makes it. Each test takes 7 s, so the bound
# the script derives from a run of them is its own number and not the floor.
[ "$1" = test ] || { echo "stand-in go: only go test is answered, not $*" >&2; exit 2; }
run=""
timeout=""
while [ $# -gt 0 ]; do
	[ "$1" = -run ] && run="$2"
	[ "$1" = -timeout ] && timeout="$2"
	shift
done
# Every bound the script gave a run, in the order the runs were made, for the harness to read.
printf '%s\n' "$timeout" >>"${TMPDIR:-/tmp}/timeouts"
tests="${run#^(}"
tests="${tests%)\$}"
package=example.test/internal/cipher/requests
event() { # <action> [test]
	printf '{"Action":"%s","Package":"%s"%s}\n' "$1" "$package" "${2:+,\"Test\":\"$2\"}"
}
output() { # <test> <line>
	printf '{"Action":"output","Package":"%s","Test":"%s","Output":"%s\\n"}\n' "$package" "$1" "$2"
}
package_output() { # <line>
	printf '{"Action":"output","Package":"%s","Output":"%s\\n"}\n' "$package" "$1"
}
# The comparison fuzz test, `-run FuzzAirlock`, answered from the copy's proxyrules fixture.go and
# its Model.lean: a fixture that says MODEL=unset fails it as testprereq.Require does under
# GITHUB_ACTIONS=true for want of the model, with its prerequisite line and then
# `--- FAIL: FuzzAirlock`, before any case reached the model; one that says MODEL=disagrees fails
# it as the two sides disagreeing does; one that says MODEL=fails fails it as a model that does not
# start does (leanModel); and a Model.lean that says BREAKS=noanswer fails it as a model that stops
# answering does (model.ask).
if [ "$run" = FuzzAirlock ]; then
	package=example.test/internal/cipher/proxyrules
	event run FuzzAirlock
	output FuzzAirlock "=== RUN   FuzzAirlock"
	case "$(cat internal/cipher/proxyrules/fixture.go internal/cipher/proxyrules/lean/Airlock/Model.lean)" in
	*MODEL=unset*) output FuzzAirlock "    airlock_fuzz_test.go:471: a prerequisite that ci.yaml's airlock-lean job must give on GitHub Actions is missing: AIRLOCK_MODEL names no built airlock-model; lake build in lean/ writes one to lean/.lake/build/bin/airlock-model" ;;
	*MODEL=disagrees*) output FuzzAirlock "    airlock_fuzz_test.go:460: Go and the Lean model disagree" ;;
	*MODEL=fails*) output FuzzAirlock "    airlock_fuzz_test.go:96: start lean model /fixture/airlock-model: fork/exec /fixture/airlock-model: exec format error" ;;
	*BREAKS=noanswer*) output FuzzAirlock "    airlock_fuzz_test.go:130: read from model: EOF" ;;
	*)
		output FuzzAirlock "--- PASS: FuzzAirlock (0.00s)"
		event pass FuzzAirlock
		package_output "ok  \\t$package\\t0.001s"
		event pass
		exit 0
		;;
	esac
	output FuzzAirlock "--- FAIL: FuzzAirlock (0.00s)"
	event fail FuzzAirlock
	package_output "FAIL\\t$package\\t0.001s"
	event fail
	exit 1
fi
# The alarm's panic: the test it was running is begun and never ended, and no `--- FAIL:` line
# is printed for it. go test attributes those lines to that test, as a real timed-out run does,
# and prints the test's time as a time.Duration rounded to the second: `1m5s` for 65 s.
if grep -q '^// ENDS=hang' internal/cipher/requests/fixture.go; then
	hung="${tests%%|*}"
	seconds="${timeout%s}"
	elapsed="${seconds}s"
	[ "$seconds" -lt 60 ] || elapsed="$((seconds / 60))m$((seconds % 60))s"
	event run "$hung"
	output "$hung" "=== RUN   $hung"
	output "$hung" "panic: test timed out after $elapsed"
	output "$hung" "\\trunning tests:"
	output "$hung" "\\t\\t$hung ($elapsed)"
	package_output "FAIL\\t$package\\t$timeout"
	event fail
	exit 1
fi
status=0
for test in ${tests//|/ }; do
	event run "$test"
	output "$test" "=== RUN   $test"
	if [[ "${BROKER_TEST_DATABASE_URL:-}" == *:1/* ]] || ! grep -q '^// ENDS=yes' internal/cipher/requests/fixture.go; then
		output "$test" "--- FAIL: $test (7.00s)"
		event fail "$test"
		status=1
	else
		output "$test" "--- PASS: $test (7.00s)"
		event pass "$test"
	fi
done
if [ "$status" = 0 ]; then
	package_output "ok  \\t$package\\t0.001s"
	event pass
else
	package_output "FAIL\\t$package\\t0.001s"
	event fail
fi
exit "$status"
EOF
chmod +x "$work/bin/go"

failures=0
check() { # <label> <want exit> <want text> <run's output> <run's exit>
	if [[ "$5" == "$2" && "$4" == *"$3"* ]]; then
		printf 'PASS: %s\n' "$1"
	else
		printf 'FAIL: %s — exit %s (want %s); output:\n%s\n' "$1" "$5" "$2" "$4"
		failures=$((failures + 1))
	fi
}
# Each run takes a RUNNER_TEMP of its own, as a runner gives one, so the events it keeps land
# under this harness's scratch and never in the go-test-events of the job running it.
runner_temp="$work/runner-temp"
run() { # <database url, or "" for none> <args...>
	local url="$1"
	shift
	if [ -n "$url" ]; then
		PATH="$work/bin:$PATH" BROKER_TEST_DATABASE_URL="$url" TMPDIR="$work" RUNNER_TEMP="$runner_temp" bash "$envoy/scripts/airlock-mutants.sh" "$@" 2>&1
	else
		env -u BROKER_TEST_DATABASE_URL PATH="$work/bin:$PATH" TMPDIR="$work" RUNNER_TEMP="$runner_temp" bash "$envoy/scripts/airlock-mutants.sh" "$@" 2>&1
	fi
}

live='postgres://fixture@127.0.0.1:5432/fixture?sslmode=disable'
dead='postgres://nobody:x@127.0.0.1:1/none?sslmode=disable&connect_timeout=2'

out="$(run "$live" requests-fixture-caught)"
check "a mutant its named test catches, on a database that answers, is caught" 0 "PASS: requests-fixture-caught" "$out" $?

# The events of that run's two go tests, one file each, named for the mutant and for which run
# wrote it (airlock-mutants.sh's events_jsonfile), where a job's upload step takes them.
check "each go test of a run keeps its events under RUNNER_TEMP, one file per run" 0 \
	"airlock-mutants-requests-fixture-caught.baseline.jsonl airlock-mutants-requests-fixture-caught.jsonl" \
	"$(cd "$runner_temp/go-test-events" && printf '%s ' *.jsonl)" 0

out="$(run "$dead" requests-fixture-caught)"
check "the same mutant on a database that refuses connections is UNKNOWN and exits 3" 3 \
	"UNKNOWN: requests-fixture-caught — its named tests fail without the mutant" "$out" $?

out="$(run "$live" requests-fixture-missed)"
check "a mutant its named test does not catch fails the run" 1 "FAIL: requests-fixture-missed" "$out" $?

out="$(run "" requests-fixture-caught)"
check "with no database the mutant is UNKNOWN and the run exits 3" 3 "UNKNOWN: requests-fixture-caught — not run" "$out" $?

out="$(run "" --skip-database-mutants requests-fixture-caught)"
check "a run whose every mutant was skipped exits 3 as UNKNOWN" 3 "UNKNOWN: no mutant ran" "$out" $?

out="$(run "" --skip-database-mutants requests-fixture-caught requests-fixture-missed)"
check "the SKIPPED line names the skipped mutant" 3 "SKIPPED: requests-fixture-caught" "$out" $?

: >"$work/timeouts"
out="$(run "$live" requests-fixture-hangs)"
check "a mutant whose named test hangs is caught at its -timeout, not read as one it passed" 0 \
	"PASS: requests-fixture-hangs" "$out" $?
# The bounds those two runs took, which the stand-in go wrote; the exits are the check above's.
check "the unpatched run takes the floor, the mutant's run the bound its time there gives" 0 \
	"60s 65s" "$(tr '\n' ' ' <"$work/timeouts")" 0

out="$(run "" lean-fixture-proof)"
check "a model mutant whose build fails in a proof is caught, naming the theorem" 0 \
	"PASS: lean-fixture-proof — caught by lake build, a proof no longer holds: fixture_two (Airlock/Proofs.lean:4:2" "$out" $?

out="$(run "" lean-fixture-model)"
check "a model mutant whose build fails outside the proofs fails the run" 1 \
	"FAIL: lean-fixture-model — the mutant does not build outside the proofs, at Airlock/Model.lean:1" "$out" $?

out="$(run "" go-fixture-disagrees)"
check "a Go mutant the comparison fuzz test fails on, the two sides disagreeing, is caught" 0 \
	"PASS: go-fixture-disagrees — caught by the comparison fuzz test" "$out" $?

out="$(run "" go-fixture-prerequisite)"
check "a Go mutant whose comparison testprereq.Require failed for want of the model is UNKNOWN and exits 3" 3 \
	"UNKNOWN: go-fixture-prerequisite — not run: the comparison failed for want of its model, before any case reached it: airlock_fuzz_test.go:471: a prerequisite" "$out" $?
check "and that mutant is not counted as caught" 0 "not counted" \
	"$([[ "$out" == *"PASS: go-fixture-prerequisite"* ]] && echo counted || echo 'not counted')" 0

out="$(run "" lean-fixture-no-program)"
check "a model mutant whose build passes and writes no executable model is UNKNOWN, not compared, and exits 3" 3 \
	"UNKNOWN: lean-fixture-no-program — not run: no executable model at" "$out" $?

out="$(run "" go-fixture-model-fails)"
check "a Go mutant whose comparison fails in this checkout's own model, not on a disagreement, is UNKNOWN and exits 3" 3 \
	"UNKNOWN: go-fixture-model-fails — not compared: the comparison failed in this checkout's own model, not on a case the two sides disagree on: airlock_fuzz_test.go:96: start lean model" "$out" $?
check "and that mutant is not counted as caught" 0 "not counted" \
	"$([[ "$out" == *"PASS: go-fixture-model-fails"* ]] && echo counted || echo 'not counted')" 0

out="$(run "" lean-fixture-no-answer)"
check "a model mutant whose mutated model stops answering a case is caught, since that model is the mutant" 0 \
	"PASS: lean-fixture-no-answer — caught by the comparison fuzz test on seed none, but a fixed case before the corpus, the mutated model failing there: airlock_fuzz_test.go:130: read from model: EOF" "$out" $?

if [ "$failures" -gt 0 ]; then
	printf '%d check(s) of airlock-mutants.sh failed\n' "$failures"
	exit 1
fi
printf 'every check of airlock-mutants.sh passed\n'
