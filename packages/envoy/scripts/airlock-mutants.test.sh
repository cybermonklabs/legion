#!/usr/bin/env bash
# airlock-mutants.test.sh: what airlock-mutants.sh counts for a mutant held to the tests it names,
# run against a fixture tree and a stand-in `go`, so no real package, database or model is used.
#
# The real script is copied into a fixture packages/envoy that holds two fixture packages, each
# with one file, fixture.go: internal/cipher/requests, with requests-* mutants of it, and
# internal/cipher/proxy, with proxy-* mutants of it. The stand-in go answers `go test -c -o <bin>`
# with a stand-in test binary, which answers `-test.run '^<Test>$'` from the fixture.go of the
# directory it runs in: TestFixtureEnds passes while the requests fixture says ENDS=yes and fails
# once a patch made it say ENDS=no, and every named test fails when BROKER_TEST_DATABASE_URL names
# port 1, as a real test does when its database refuses the connection. The proxy fixture says,
# for each protocol, whether TestFixtureProxy passes, fails, skips, hangs or crashes. A crash
# ends the binary with no verdict. The binary runs the protocol AIRLOCK_PROXY_TEST_PROTOCOL
# names, or both if unset. It prints a banner before each protocol as the proxy's TestMain does.
# It answers a hang as go test's alarm does, with no verdict. The stand-in go also answers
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
#   - a model mutant (lean-*) whose `lake build` fails in Airlock/Proofs.lean is PASS and names
#     the theorem the error's line is in, and one whose build fails in another file is FAIL and
#     the run exits 1, since a mutant that does not build is no proof that no longer holds. The
#     fixture holds a Lean project of two files and a stand-in `lake` that fails where the
#     mutated Model.lean's BREAKS line says.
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
#   - a deadline of 30s or an invalid duration is refused;
#   - a patch with stale context (needing fuzz) or a context-free mid-file hunk is rejected as
#     not applying (FAIL, exit 1) rather than applied or counted caught;
#   - missing GNU patch or missing git exits 3 as UNKNOWN, with no git-only fallback.
set -uo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fx="$work/repo"
envoy="$fx/packages/envoy"
mkdir -p "$envoy/scripts" "$envoy/internal/cipher/requests/testdata/mutants" "$work/bin"
cp "$script_dir/airlock-mutants.sh" "$envoy/scripts/"
printf 'package requests\n\n// ENDS=yes\n' >"$envoy/internal/cipher/requests/fixture.go"

mutant() { # <name> <the line its patch writes in place of "// ENDS=yes"> <the test it names>
	cat >"$envoy/internal/cipher/requests/testdata/mutants/$1.patch" <<EOF
# $1: a fixture mutant.
# must fail: $3

--- a/packages/envoy/internal/cipher/requests/fixture.go
+++ b/packages/envoy/internal/cipher/requests/fixture.go
@@ -1,3 +1,3 @@
 package requests
 
-// ENDS=yes
+$2
EOF
}

lean="$envoy/internal/cipher/proxyrules/lean"
mkdir -p "$lean/Airlock" "$envoy/internal/cipher/proxyrules/testdata/mutants"
printf -- '-- BREAKS=none\n' >"$lean/Airlock/Model.lean"
printf 'theorem fixture_one : True := trivial\n\ntheorem fixture_two : True := by\n  trivial\n' >"$lean/Airlock/Proofs.lean"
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

cat >"$work/bin/lake" <<'EOF'
#!/usr/bin/env bash
# The stand-in lake: `lake build` in the copy's Lean project fails where Model.lean's BREAKS line
# says, as a real build fails in a proof or in the model, and an error names the line it is on.
[ "$1" = build ] || { echo "stand-in lake: only lake build is answered, not $*" >&2; exit 2; }
case "$(cat Airlock/Model.lean)" in
*BREAKS=proof*) echo "error: Airlock/Proofs.lean:4:2: unsolved goals"; exit 1 ;;
*BREAKS=model*) echo "error: Airlock/Model.lean:1:0: unknown identifier"; exit 1 ;;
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
while [ $# -gt 0 ]; do
	case "$1" in
	-test.run) run="$2"; shift ;;
	-test.timeout) deadline="$2"; shift ;;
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
		echo "=== RUN   $test"
		if [[ -n "$protocol" ]]; then
			if grep -Fxq "// $protocol=hangs" fixture.go; then
				printf 'panic: test timed out after %s\n\trunning tests:\n\t\t%s (%s)\n' "$deadline" "$test" "$deadline"
				exit 2
			fi
			if grep -Fxq "// $protocol=skips" fixture.go; then
				echo "    fixture_test.go:1: the stand-in skips in the $protocol run"
				echo "--- SKIP: $test (0.00s)"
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
			echo "--- FAIL: $test (0.00s)"
			status=1
		else
			echo "--- PASS: $test (0.00s)"
		fi
	done
done
exit "$status"
EOF
chmod +x "$work/bin/fixture.test"

cat >"$work/bin/go" <<'EOF'
#!/usr/bin/env bash
[ "$1" = test ] || { echo "stand-in go: only go test is answered, not $*" >&2; exit 2; }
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
run() { # <database url, or "" for none> <args...>
	local url="$1"
	shift
	if [ -n "$url" ]; then
		PATH="$work/bin:$PATH" BROKER_TEST_DATABASE_URL="$url" TMPDIR="$work" bash "$envoy/scripts/airlock-mutants.sh" "$@" 2>&1
	else
		env -u BROKER_TEST_DATABASE_URL PATH="$work/bin:$PATH" TMPDIR="$work" bash "$envoy/scripts/airlock-mutants.sh" "$@" 2>&1
	fi
}

live='postgres://fixture@127.0.0.1:5432/fixture?sslmode=disable'
dead='postgres://nobody:x@127.0.0.1:1/none?sslmode=disable&connect_timeout=2'

out="$(run "$live" requests-fixture-caught)"
check "a mutant its named test catches, on a database that answers, is caught" 0 "PASS: requests-fixture-caught" "$out" $?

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

: >"$FIXTURE_RUNS"
out="$(run "" proxy-fixture-caught)"
check "a proxy mutant caught in both runs passes" 0 \
	"PASS: proxy-fixture-caught — caught by each test it names, in the http/1.1 run and in the h2 run: TestFixtureProxy" "$out" $?
want_runs=$'http/1.1 ^TestFixtureProxy$ 90s\nh2 ^TestFixtureProxy$ 90s\nhttp/1.1 ^TestFixtureProxy$ 90s\nh2 ^TestFixtureProxy$ 90s'
check_runs "each proxy test and protocol has a process with its own 90s deadline" "$want_runs"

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

# Stale context: a patch whose surrounding context drifted would apply under default fuzz,
# but --fuzz=0 must reject it as not applying rather than mutate or count it caught.
printf 'package proxy\n\n// context-line-1\n// http/1.1=pass\n// h2=pass\n// context-line-2\n' >"$proxy/fixture.go"
cat >"$proxy/testdata/mutants/proxy-fixture-stale-context.patch" <<'EOF'
# proxy-fixture-stale-context: context drifted on line 3.
# must fail: TestFixtureProxy

--- a/packages/envoy/internal/cipher/proxy/fixture.go
+++ b/packages/envoy/internal/cipher/proxy/fixture.go
@@ -2,5 +2,5 @@
 
 // context-line-STALE
-// http/1.1=pass
-// h2=pass
+// http/1.1=fail
+// h2=fail
 // context-line-2
EOF
out="$(run "" proxy-fixture-stale-context)"
check "a mutant whose context drifted is rejected under --fuzz=0 rather than applied" 1 \
	"FAIL: proxy-fixture-stale-context — the patch does not apply" "$out" $?

# Context-free hunk in the middle of a file: GNU patch --fuzz=0 accepts it by line number,
# but git apply --check refuses it, so the dual check must reject it as not applying.
cat >"$proxy/testdata/mutants/proxy-fixture-no-context.patch" <<'EOF'
# proxy-fixture-no-context: zero-context hunk in the middle of the file.
# must fail: TestFixtureProxy

--- a/packages/envoy/internal/cipher/proxy/fixture.go
+++ b/packages/envoy/internal/cipher/proxy/fixture.go
@@ -4,2 +4,2 @@
-// http/1.1=pass
-// h2=pass
+// http/1.1=fail
+// h2=fail
EOF
out="$(run "" proxy-fixture-no-context)"
check "a context-free mid-file mutant is rejected by the dual check" 1 \
	"FAIL: proxy-fixture-no-context — the patch does not apply" "$out" $?
printf 'package proxy\n\n// http/1.1=pass\n// h2=pass\n' >"$proxy/fixture.go"

# Missing required tools: missing GNU patch or missing git must exit 3 as UNKNOWN, with no
# git-only fallback when patch is absent.
run_without_tool() { # <tool to hide> <args...>
	local hide="$1" dir="$work/path-without-$1" cmd
	shift
	rm -rf "$dir"
	mkdir -p "$dir"
	for cmd in bash go git patch timeout cp rm mktemp cat grep sed awk tr wc head tail cut sort basename dirname env mkdir; do
		[ "$cmd" = "$hide" ] && continue
		if [ -x "$work/bin/$cmd" ]; then
			ln -sf "$work/bin/$cmd" "$dir/$cmd"
		elif command -v "$cmd" >/dev/null 2>&1; then
			ln -sf "$(command -v "$cmd")" "$dir/$cmd"
		fi
	done
	PATH="$dir" BROKER_TEST_DATABASE_URL="" bash "$envoy/scripts/airlock-mutants.sh" "$@" 2>&1
}
out="$(run_without_tool patch proxy-fixture-caught)"
check "missing GNU patch exits 3 as UNKNOWN with no git-only fallback" 3 \
	"UNKNOWN: GNU patch is not on PATH" "$out" $?
out="$(run_without_tool git proxy-fixture-caught)"
check "missing git exits 3 as UNKNOWN" 3 \
	"UNKNOWN: git is not on PATH" "$out" $?

if [ "$failures" -gt 0 ]; then
	printf '%d check(s) of airlock-mutants.sh failed\n' "$failures"
	exit 1
fi
printf 'every check of airlock-mutants.sh passed\n'
