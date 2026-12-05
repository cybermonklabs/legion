#!/usr/bin/env bash
# airlock-mutants.test.sh: what airlock-mutants.sh counts for a mutant held to the tests it names,
# run against a fixture tree and a stand-in `go`, so no real package, database or model is used.
# The fixture holds the real .github/scripts/go-test.sh and go-test.jq, which the script's
# comparison fuzz test runs under, and the real gotestsum runs the stand-in go, as a CI run would.
#
# The real script is copied into a fixture packages/envoy of module example.test that holds two
# fixture packages, each with one file, fixture.go: internal/cipher/requests, with requests-*
# mutants of it, and internal/cipher/proxy, with proxy-* mutants of it, beside the model's and the
# Go mutants' fixtures below. The stand-in go answers `go test -c -o <bin>`
# with a stand-in test binary, which answers `-test.run '^<Test>$'` from the fixture.go of the
# directory it runs in: TestFixtureEnds passes while the requests fixture says ENDS=yes and fails
# once a patch made it say ENDS=no, and every named test fails when BROKER_TEST_DATABASE_URL names
# port 1, as a real test does when its database refuses the connection. The proxy fixture says,
# for each protocol, whether TestFixtureProxy passes, fails, skips, hangs or crashes. A crash
# ends the binary with no verdict. The binary runs the protocol AIRLOCK_PROXY_TEST_PROTOCOL
# names, or both if unset. It prints a banner before each protocol as the proxy's TestMain does.
# It answers a hang as go test's alarm does, with no verdict. Under -test.v=test2json it marks
# each framing line with ^V, as a real test binary does, and the stand-in go answers
# `go tool test2json -t -p <package>` with the run, output, pass, fail and skip events of what the
# binary printed, its marks taken off. The stand-in go also answers
# the form the script used before each named test had runs of its own, `go test -run
# '^(<Test>|...)$' <package>`, both protocols in one binary, so this file run beside that script
# shows what it counted. It holds the script to:
#   - a mutant its named test catches, on a database that answers, is PASS and the run exits 0;
#   - the same mutant on a database that refuses connections is UNKNOWN ("its named tests fail
#     without the mutant") and the run exits 3, since the failure is the database's and not the
#     mutant's: the named tests are run on the unpatched copy first and must pass there;
#   - a mutant its named test does not catch is FAIL and the run exits 1, so the first run on the
#     unpatched copy hides no hole;
#   - with no database, the mutant is UNKNOWN and the run exits 3; with --skip-database-mutants it
#     is SKIPPED, and a run in which no mutant ran at all still exits 3, as UNKNOWN;
#   - each run keeps its test2json events in a file of its own under the RUNNER_TEMP the run is
#     given, in untraced-test-events, named for the mutant, for which side of it ran and for the
#     protocol, so that a CI job's "Upload the untraced test events" step keeps them: the runs of a
#     requests mutant leave airlock-mutants-<mutant>.baseline.jsonl and
#     airlock-mutants-<mutant>.jsonl there, a proxy mutant's a file of each side for each of its
#     two protocols, and a Go mutant's comparison airlock-mutants-<mutant>.compare.jsonl; each
#     named test's events hold its verdict in that run, under the package's import path;
#   - a model mutant (lean-*) whose `lake build` fails in Airlock/Proofs.lean is PASS and names
#     the theorem the error's line is in, and one whose build fails in another file is FAIL and
#     the run exits 1, since a mutant that does not build is no proof that no longer holds. The
#     fixture holds a Lean project of two files and a stand-in `lake` that fails where the
#     mutated Model.lean's BREAKS line says.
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
#   - proxy mutants are caught only if their named test fails in both protocol runs;
#   - a named test that passes or skips in the patched h2 run is a hole, even if HTTP/1.1 caught
#     the mutant, and the line of a skip says the test was skipped in that run;
#   - a named test that times out, or whose test binary crashes, in the patched h2 run gives no
#     verdict and is refused as a test that did not run to a verdict; the line of a timeout says
#     its deadline or a kill ended it, and the line of a crash says the binary ended before the
#     test gave a verdict, and never that a deadline or a kill ended it, which did not happen;
#   - a failure in the unpatched h2 run leaves the mutant UNKNOWN;
#   - the unpatched and patched tests have separate processes for each protocol, each with
#     the default deadline of 90s;
#   - a proxy mutant named twice is caught twice;
#   - a proxy mutant with `# fails in: http/1.1` is caught when only the patched HTTP/1.1
#     run fails. The unpatched copy still runs both protocols;
#   - an invalid protocol or two `# fails in:` lines are refused;
#   - a deadline of 30s or an invalid duration is refused.
set -uo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fx="$work/repo"
envoy="$fx/packages/envoy"
mkdir -p "$envoy/scripts" "$envoy/internal/cipher/requests/testdata/mutants" "$work/bin" "$fx/.github/scripts"
cp "$script_dir/airlock-mutants.sh" "$envoy/scripts/"
# The real runner the script's comparison fuzz test goes through, and the jsonfile reader it ends
# with, so the fixture run takes the same path a CI run takes; gotestsum is the real one, which
# runs the stand-in go below.
cp "$script_dir/../../../.github/scripts/go-test.sh" "$script_dir/../../../.github/scripts/go-test.jq" "$fx/.github/scripts/"
# The module path the script reads each package's import path off, for its events.
printf 'module example.test\n' >"$envoy/go.mod"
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

proxy="$envoy/internal/cipher/proxy"
mkdir -p "$proxy/testdata/mutants"
printf 'package proxy\n\n// http/1.1=pass\n// h2=pass\n' >"$proxy/fixture.go"
proxy_mutant() { # <name> <h2 outcome, when HTTP/1.1 fails> [<fails-in value>...]
	local name="$1" h2="$2" fails_in=""
	if [[ $# -gt 2 ]]; then
		fails_in="$(printf '# fails in: %s\n' "${@:3}")"$'\n'
	fi
	cat >"$proxy/testdata/mutants/$name.patch" <<EOF
# $name: a fixture proxy mutant.
# must fail: TestFixtureProxy
$fails_in
--- a/packages/envoy/internal/cipher/proxy/fixture.go
+++ b/packages/envoy/internal/cipher/proxy/fixture.go
@@ -1,4 +1,4 @@
 package proxy
 
-// http/1.1=pass
-// h2=pass
+// http/1.1=fail
+// h2=$h2
EOF
}
proxy_mutant proxy-fixture-caught fail
proxy_mutant proxy-fixture-missed pass
proxy_mutant proxy-fixture-hangs hangs
proxy_mutant proxy-fixture-broken-baseline fail
proxy_mutant proxy-fixture-http-only pass http/1.1
proxy_mutant proxy-fixture-invalid pass h3
proxy_mutant proxy-fixture-duplicate pass http/1.1 http/1.1
proxy_mutant proxy-fixture-skips skips
proxy_mutant proxy-fixture-crashes crashes

export FIXTURE_RUNS="$work/runs"
unset AIRLOCK_MUTANT_RUN_TIMEOUT AIRLOCK_PROXY_TEST_PROTOCOL
cat >"$work/bin/fixture.test" <<'EOF'
#!/usr/bin/env bash
run=""
deadline=""
mark=""
while [ $# -gt 0 ]; do
	case "$1" in
	-test.run) run="$2"; shift ;;
	-test.timeout) deadline="$2"; shift ;;
	-test.v=test2json) mark=$'\x16' ;;
	esac
	shift
done
printf '%s %s %s\n' "${AIRLOCK_PROXY_TEST_PROTOCOL:-both}" "$run" "$deadline" >>"$FIXTURE_RUNS"
tests="${run#^}"
tests="${tests%\$}"
tests="${tests#\(}"
tests="${tests%\)}"
IFS='|' read -ra tests <<<"$tests"
protocols=("")
if grep -Fxq 'package proxy' fixture.go; then
	if [[ -n "${AIRLOCK_PROXY_TEST_PROTOCOL:-}" ]]; then
		protocols=("$AIRLOCK_PROXY_TEST_PROTOCOL")
	else
		protocols=(http/1.1 h2)
	fi
fi
status=0
for protocol in "${protocols[@]}"; do
	if [[ -n "$protocol" ]]; then
		echo "proxy: every rig's client speaks $protocol to a bound host in the run below"
	fi
	for test in "${tests[@]}"; do
		echo "$mark=== RUN   $test"
		if [[ -n "$protocol" ]]; then
			if grep -Fxq "// $protocol=hangs" fixture.go; then
				printf 'panic: test timed out after %s\n\trunning tests:\n\t\t%s (%s)\n' "$deadline" "$test" "$deadline"
				exit 2
			fi
			if grep -Fxq "// $protocol=skips" fixture.go; then
				echo "    fixture_test.go:1: the stand-in skips in the $protocol run"
				echo "$mark--- SKIP: $test (0.00s)"
				continue
			fi
			if grep -Fxq "// $protocol=crashes" fixture.go; then
				printf 'panic: the stand-in crashed in a goroutine of its own\n\ngoroutine 7 [running]:\n'
				exit 2
			fi
			pattern="// $protocol=pass"
		else
			pattern='// ENDS=yes'
		fi
		if [[ "${BROKER_TEST_DATABASE_URL:-}" == *:1/* ]] || ! grep -Fq "$pattern" fixture.go; then
			echo "$mark--- FAIL: $test (0.00s)"
			status=1
		else
			echo "$mark--- PASS: $test (0.00s)"
		fi
	done
done
exit "$status"
EOF
chmod +x "$work/bin/fixture.test"

cat >"$work/bin/go" <<'EOF'
#!/usr/bin/env bash
# `go tool test2json -t -p <package>`: a test binary's output on standard input as test2json
# events, one output event per line with its ^V mark taken off, a run event before each
# `=== RUN` line and a pass, fail or skip event after each `--- PASS`, `--- FAIL` or `--- SKIP`.
if [ "$1" = tool ]; then
	[ "$2" = test2json ] || { echo "stand-in go: only go tool test2json is answered, not $*" >&2; exit 2; }
	package=""
	while [ $# -gt 0 ]; do
		[ "$1" = -p ] && package="$2"
		shift
	done
	exec jq -cR --arg package "$package" '
		ltrimstr("\u0016") as $line
		| (first($line | capture("^=== RUN   (?<test>[^ ]+)$")) // null) as $run
		| (first($line | capture("^--- (?<verdict>PASS|FAIL|SKIP): (?<test>[^ ]+) ")) // null) as $result
		| (if $run then {Action: "run", Package: $package, Test: $run.test} else empty end),
			{Action: "output", Package: $package, Output: ($line + "\n")},
			(if $result then {Action: ($result.verdict | ascii_downcase), Package: $package, Test: $result.test} else empty end)'
fi
[ "$1" = test ] || { echo "stand-in go: only go test and go tool test2json are answered, not $*" >&2; exit 2; }
shift
if [[ "$1" == -c && "$2" == -o ]]; then
	cp "$(dirname "$0")/fixture.test" "$3"
	exit $?
fi
run=""
while [ $# -gt 1 ]; do
	if [[ "$1" == -run ]]; then
		run="$2"
		shift
	fi
	shift
done
# The comparison fuzz test, which gotestsum runs as `go test -json ... -run FuzzAirlock
# ./internal/cipher/proxyrules/`, so it is answered with that run's test2json events, read from
# the copy's proxyrules fixture.go and its Model.lean: a fixture that says MODEL=unset fails it as
# testprereq.Require does under GITHUB_ACTIONS=true for want of the model, with its prerequisite
# line and then `--- FAIL: FuzzAirlock`, before any case reached the model; one that says
# MODEL=disagrees fails it as the two sides disagreeing does; one that says MODEL=fails fails it
# as a model that does not start does (leanModel); and a Model.lean that says BREAKS=noanswer
# fails it as a model that stops answering does (model.ask). gotestsum's standard-verbose format
# prints each Output line as it stands, which is where airlock-mutants.sh reads them.
if [ "$run" = FuzzAirlock ]; then
	package=example.test/internal/cipher/proxyrules
	event() { # <action> [test]
		printf '{"Action":"%s","Package":"%s"%s}\n' "$1" "$package" "${2:+,\"Test\":\"$2\"}"
	}
	output() { # <test> <line>
		printf '{"Action":"output","Package":"%s","Test":"%s","Output":"%s\\n"}\n' "$package" "$1" "$2"
	}
	package_output() { # <line>
		printf '{"Action":"output","Package":"%s","Output":"%s\\n"}\n' "$package" "$1"
	}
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
binary="$(cd "$(dirname "$0")" && pwd)/fixture.test"
cd "$1" || exit 2
unset AIRLOCK_PROXY_TEST_PROTOCOL
exec "$binary" -test.run "$run" -test.timeout 10m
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
check_runs() { # <label> <want run log>
	local actual_runs runs_status=0
	actual_runs="$(<"$FIXTURE_RUNS")"
	[[ "$actual_runs" == "$2" ]] || runs_status=1
	check "$1" 0 "$2" "$actual_runs" "$runs_status"
}
# Each run takes a RUNNER_TEMP of its own, as a runner gives one, so the events it keeps land
# under this harness's scratch and never in the untraced-test-events of the job running it.
runner_temp="$work/runner-temp"
events="$runner_temp/untraced-test-events"
run() { # <database url, or "" for none> <args...>
	local url="$1"
	shift
	if [ -n "$url" ]; then
		PATH="$work/bin:$PATH" BROKER_TEST_DATABASE_URL="$url" TMPDIR="$work" RUNNER_TEMP="$runner_temp" bash "$envoy/scripts/airlock-mutants.sh" "$@" 2>&1
	else
		env -u BROKER_TEST_DATABASE_URL PATH="$work/bin:$PATH" TMPDIR="$work" RUNNER_TEMP="$runner_temp" bash "$envoy/scripts/airlock-mutants.sh" "$@" 2>&1
	fi
}
# verdicts <package> <test> <jsonfile>...: the action of each pass, fail or skip event of <test>
# in <package>, file by file, space-separated.
verdicts() {
	local package="$1" test="$2"
	shift 2
	jq -r --arg package "$package" --arg test "$test" \
		'select(.Package == $package and .Test == $test and (.Action | IN("pass", "fail", "skip"))) | .Action' "$@" |
		tr '\n' ' '
}

live='postgres://fixture@127.0.0.1:5432/fixture?sslmode=disable'
dead='postgres://nobody:x@127.0.0.1:1/none?sslmode=disable&connect_timeout=2'

out="$(run "$live" requests-fixture-caught)"
check "a mutant its named test catches, on a database that answers, is caught" 0 "PASS: requests-fixture-caught" "$out" $?

# The events of that run's two test binary runs, one file for each side, named for the mutant and
# for which side wrote it (airlock-mutants.sh's events_jsonfile), where a job's upload step takes them.
check "each run keeps its events under RUNNER_TEMP, one file for each side of the mutant" 0 \
	"airlock-mutants-requests-fixture-caught.baseline.jsonl airlock-mutants-requests-fixture-caught.jsonl" \
	"$(cd "$events" && printf '%s ' *.jsonl)" 0
check "each file holds the named test's verdict on its side, under the package's import path" 0 \
	"pass fail " \
	"$(verdicts example.test/internal/cipher/requests TestFixtureEnds "$events/airlock-mutants-requests-fixture-caught.baseline.jsonl" "$events/airlock-mutants-requests-fixture-caught.jsonl")" 0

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

out="$(run "" lean-fixture-proof)"
check "a model mutant whose build fails in a proof is caught, naming the theorem" 0 \
	"PASS: lean-fixture-proof — caught by lake build, a proof no longer holds: fixture_two (Airlock/Proofs.lean:4:2" "$out" $?

out="$(run "" lean-fixture-model)"
check "a model mutant whose build fails outside the proofs fails the run" 1 \
	"FAIL: lean-fixture-model — the mutant does not build outside the proofs, at Airlock/Model.lean:1" "$out" $?

out="$(run "" go-fixture-disagrees)"
check "a Go mutant the comparison fuzz test fails on, the two sides disagreeing, is caught" 0 \
	"PASS: go-fixture-disagrees — caught by the comparison fuzz test" "$out" $?
check "the comparison keeps its events in a file of its own, which holds its verdict" 0 "fail " \
	"$(verdicts example.test/internal/cipher/proxyrules FuzzAirlock "$events/airlock-mutants-go-fixture-disagrees.compare.jsonl")" 0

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

: >"$FIXTURE_RUNS"
rm -rf -- "$events"
out="$(run "" proxy-fixture-caught)"
check "a proxy mutant caught in both runs passes" 0 \
	"PASS: proxy-fixture-caught — caught by each test it names, in the http/1.1 run and in the h2 run: TestFixtureProxy" "$out" $?
want_runs=$'http/1.1 ^TestFixtureProxy$ 90s\nh2 ^TestFixtureProxy$ 90s\nhttp/1.1 ^TestFixtureProxy$ 90s\nh2 ^TestFixtureProxy$ 90s'
check_runs "each proxy test and protocol has a process with its own 90s deadline" "$want_runs"
check "a proxy mutant's runs keep their events in a file for each side and protocol" 0 \
	"airlock-mutants-proxy-fixture-caught.baseline.h2.jsonl airlock-mutants-proxy-fixture-caught.baseline.http-1.1.jsonl airlock-mutants-proxy-fixture-caught.h2.jsonl airlock-mutants-proxy-fixture-caught.http-1.1.jsonl" \
	"$(cd "$events" && printf '%s ' *.jsonl)" 0
check "each file holds the named test's verdict in its run" 0 "pass pass fail fail " \
	"$(verdicts example.test/internal/cipher/proxy TestFixtureProxy "$events"/airlock-mutants-proxy-fixture-caught.{baseline.h2,baseline.http-1.1,h2,http-1.1}.jsonl)" 0

out="$(run "" proxy-fixture-caught proxy-fixture-caught)"
check "a proxy mutant named twice is caught twice" 0 "2 mutants, each caught" "$out" $?

out="$(run "" proxy-fixture-missed)"
check "a proxy mutant missed in h2 fails the run" 1 \
	"FAIL: proxy-fixture-missed — not caught by every test it names: TestFixtureProxy (passed in the h2 run)" "$out" $?

out="$(run "" proxy-fixture-hangs)"
check "a proxy mutant with no verdict in h2 fails the run" 1 \
	"FAIL: proxy-fixture-hangs — a test it names did not run to a verdict: TestFixtureProxy (no verdict in the h2 run: its deadline or a kill ended it)" "$out" $?

out="$(run "" proxy-fixture-skips)"
status=$?
check "a proxy mutant whose named test skips in h2 fails the run" 1 "FAIL: proxy-fixture-skips — " "$out" $status
check "the line of a named test that skips in h2 says it was skipped in the h2 run" 1 \
	"TestFixtureProxy (skipped in the h2 run" "$out" $status
lied=0
[[ "$out" != *"its deadline or a kill ended it"* ]] || lied=1
check "the line of a skipped named test does not say a deadline or a kill ended it" 0 "" "$out" $lied

out="$(run "" proxy-fixture-crashes)"
status=$?
check "a proxy mutant whose test binary crashes in h2 fails the run, with no verdict in the h2 run" 1 \
	"TestFixtureProxy (no verdict in the h2 run: the test binary ended before the test gave a verdict" "$out" $status
lied=0
[[ "$out" != *"its deadline or a kill ended it"* ]] || lied=1
check "the line of a binary that crashed does not say a deadline or a kill ended it" 0 "" "$out" $lied

printf 'package proxy\n\n// http/1.1=pass\n// h2=fail\n' >"$proxy/fixture.go"
out="$(run "" proxy-fixture-broken-baseline)"
check "a proxy mutant with a failing unpatched h2 run is UNKNOWN" 3 \
	"UNKNOWN: proxy-fixture-broken-baseline — its named tests fail without the mutant: TestFixtureProxy (failed in the h2 run)" "$out" $?
printf 'package proxy\n\n// http/1.1=pass\n// h2=pass\n' >"$proxy/fixture.go"

for duration in 30s soon; do
	out="$(AIRLOCK_MUTANT_RUN_TIMEOUT="$duration" run "" proxy-fixture-caught)"
	check "an invalid test deadline ($duration) exits 2" 2 \
		"invalid AIRLOCK_MUTANT_RUN_TIMEOUT $duration" "$out" $?
done

: >"$FIXTURE_RUNS"
out="$(run "" proxy-fixture-http-only)"
check "a one-run proxy mutant is caught in the http/1.1 run alone" 0 \
	"PASS: proxy-fixture-http-only — caught by each test it names, in the http/1.1 run alone (its header: fails in http/1.1): TestFixtureProxy" "$out" $?
check_runs "a one-run proxy mutant runs both protocols before the patch and only http/1.1 after" \
	$'http/1.1 ^TestFixtureProxy$ 90s\nh2 ^TestFixtureProxy$ 90s\nhttp/1.1 ^TestFixtureProxy$ 90s'

out="$(run "" proxy-fixture-invalid)"
check "a proxy mutant naming h3 is refused" 1 \
	"FAIL: proxy-fixture-invalid — invalid header line '# fails in: h3'" "$out" $?

out="$(run "" proxy-fixture-duplicate)"
check "a proxy mutant with two fails-in lines is refused" 1 \
	"FAIL: proxy-fixture-duplicate — the patch header has more than one '# fails in:' line" "$out" $?

if [ "$failures" -gt 0 ]; then
	printf '%d check(s) of airlock-mutants.sh failed\n' "$failures"
	exit 1
fi
printf 'every check of airlock-mutants.sh passed\n'
