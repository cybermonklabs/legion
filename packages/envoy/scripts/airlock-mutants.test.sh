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
#   - a deadline of 30s or an invalid duration is refused.
#
# The fixture packages/envoy and packages/envoy/infra are Go modules, as in the tree, and the
# stand-in go refuses a package built from a module that does not hold it, or without GOWORK=off.
# Its nats fixture packages (natsgrant, infra/routes, infra/core) hold a fixture.go that says each
# test's outcome, `// <Test>[/<row>...]=<pass|fail|skip|hangs|callout> [<seconds>] [writes]`; the
# stand-in go answers each with another stand-in binary, which prints go test's nested RUN lines and
# indented verdicts, takes `<seconds>` for the time the test took (a deadline shorter than that is a
# hang), and for `callout` passes while the calloutd that ENVOY_TEST_BINARIES names under TEST_SRCDIR
# says grant=narrow, and gives no verdict where there is none. The stand-in go builds calloutd,
# whose version names its tree, from internal/cipher/natscallout/fixture.go's GRANT line, and fails to build
# it once internal/testnats/cmd/calloutd/main.go says BUILDS=no. For the nats-* class it holds the
# script to:
#   - a mutant its named test catches is PASS, prints the test's BASELINE, runs the unpatched test on
#     $TMPDIR/airlock-mutants/original under the 30m baseline deadline and the patched one on
#     $TMPDIR/airlock-mutants/copy, and the run exits 0; one its named test does not catch is FAIL and
#     the run exits 1;
#   - a header with no `# package:` line, a package that names no test, a line of another form (a
#     misspelt `# must fail:`, or a first line that names another patch) or two patches of one name
#     is refused before anything runs, and the run exits 2, as for an invalid baseline deadline; the
#     refusal of a line of another form names the patch and that line;
#   - a run while another process holds $TMPDIR/airlock-mutants.lock exits 2 naming that lock,
#     before it builds or runs anything, and leaves the trees under $TMPDIR/airlock-mutants as they
#     were; a run with no flock on PATH exits 2 naming flock;
#   - a mutant naming tests of two packages is caught only when both fail, and a package under
#     ./infra/ is built from the copy's infra module;
#   - a subtest of one level and of two levels is run by its anchored levels and its indented
#     verdict counts;
#   - a mutant named twice runs and prints its baseline once;
#   - a baseline longer than AIRLOCK_MUTANT_RUN_TIMEOUT still passes, and sizes the patched run's
#     deadline at twice the baseline plus 30s;
#   - a baseline that fails, skips or gives no verdict leaves the mutant UNKNOWN, and so does a
#     patched run that gives no verdict or a calloutd that does not build from the patched copy;
#   - an ./infra/core/ test reaches the calloutd built from its own tree, unpatched and patched, by
#     cmdtest's ENVOY_TEST_BINARIES manifest and TEST_SRCDIR;
#   - a patched copy that is not the unpatched tree once the patch is reversed fails the run.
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

printf 'module github.com/sjawhar/envoy\n' >"$envoy/go.mod"
mkdir -p "$envoy/infra" "$envoy/natsgrant/testdata/mutants" "$envoy/infra/routes/testdata/mutants" \
	"$envoy/infra/core/testdata/mutants" "$envoy/internal/cipher/natscallout" "$envoy/internal/testnats/cmd/calloutd"
printf 'module github.com/sjawhar/envoy/infra\n' >"$envoy/infra/go.mod"
cat >"$envoy/natsgrant/fixture.go" <<'EOF'
package natsgrant

// nats fixture
// TestNatsGrant=pass
// TestNatsHole=pass
// TestNatsRows/narrow=pass
// TestNatsRows/held/narrow=pass
// TestNatsSlow=pass 40
// TestNatsBaselineFails=fail
// TestNatsBaselineSkips=skip
// TestNatsBaselineHangs=hangs
// TestNatsHangs=pass
// TestNatsWrites=pass
EOF
printf 'package routes\n\n// nats fixture\n// TestRoutes=pass\n' >"$envoy/infra/routes/fixture.go"
printf 'package core\n\n// nats fixture\n// TestCalloutGrantIsNarrow=callout\n' >"$envoy/infra/core/fixture.go"
printf 'package natscallout\n\n// GRANT=narrow\n' >"$envoy/internal/cipher/natscallout/fixture.go"
printf 'package main\n\n// BUILDS=yes\n' >"$envoy/internal/testnats/cmd/calloutd/main.go"
nats_diff() { # <file under packages/envoy> <one of its lines> <the line a patch writes in its place>
	diff -u --label "a/packages/envoy/$1" --label "b/packages/envoy/$1" "$envoy/$1" <(sed "s|^$2\$|$3|" "$envoy/$1")
}
nats_mutant() { # <registered directory> <name> <header line>...; its diff on stdin
	{
		printf '# %s: a fixture nats mutant.\n' "$2"
		printf '%s\n' "${@:3}"
		cat
	} >"$envoy/$1/testdata/mutants/$2.patch"
}
nats_diff natsgrant/fixture.go '// TestNatsGrant=pass' '// TestNatsGrant=fail' |
	nats_mutant natsgrant nats-fixture-caught '# package: ./natsgrant/' '# must fail: TestNatsGrant'
nats_diff natsgrant/fixture.go '// TestNatsHole=pass' '// TestNatsHole=pass 0' |
	nats_mutant natsgrant nats-fixture-missed '# package: ./natsgrant/' '# must fail: TestNatsHole'
nats_diff natsgrant/fixture.go '// TestNatsGrant=pass' '// TestNatsGrant=fail' |
	nats_mutant natsgrant nats-fixture-no-package '# must fail: TestNatsGrant'
nats_diff natsgrant/fixture.go '// TestNatsGrant=pass' '// TestNatsGrant=fail' |
	nats_mutant natsgrant nats-fixture-package-without-test '# package: ./natsgrant/'
nats_diff natsgrant/fixture.go '// TestNatsGrant=pass' '// TestNatsGrant=fail' |
	nats_mutant natsgrant nats-fixture-misspelt-line '# package: ./natsgrant/' '# must fail: TestNatsGrant' \
		'# must-fail: TestNatsHole'
{
	printf '%s\n' '# nats-fixture-caught: the title of another patch.' '# package: ./natsgrant/' '# must fail: TestNatsGrant'
	nats_diff natsgrant/fixture.go '// TestNatsGrant=pass' '// TestNatsGrant=fail'
} >"$envoy/natsgrant/testdata/mutants/nats-fixture-other-title.patch"
for dir in natsgrant infra/routes; do
	nats_diff natsgrant/fixture.go '// TestNatsGrant=pass' '// TestNatsGrant=fail' |
		nats_mutant "$dir" nats-fixture-twice '# package: ./natsgrant/' '# must fail: TestNatsGrant'
done
{
	nats_diff natsgrant/fixture.go '// TestNatsGrant=pass' '// TestNatsGrant=fail'
	nats_diff infra/routes/fixture.go '// TestRoutes=pass' '// TestRoutes=fail'
} | nats_mutant infra/routes nats-fixture-two-packages '# package: ./natsgrant/' '# must fail: TestNatsGrant' \
	'# package: ./infra/routes/' '# must fail: TestRoutes'
nats_diff natsgrant/fixture.go '// TestNatsGrant=pass' '// TestNatsGrant=fail' |
	nats_mutant infra/routes nats-fixture-two-packages-one-missed '# package: ./natsgrant/' '# must fail: TestNatsGrant' \
		'# package: ./infra/routes/' '# must fail: TestRoutes'
nats_diff natsgrant/fixture.go '// TestNatsRows/narrow=pass' '// TestNatsRows/narrow=fail' |
	nats_mutant natsgrant nats-fixture-subtest '# package: ./natsgrant/' '# must fail: TestNatsRows/narrow'
nats_diff natsgrant/fixture.go '// TestNatsRows/held/narrow=pass' '// TestNatsRows/held/narrow=fail' |
	nats_mutant natsgrant nats-fixture-subtest-two-levels '# package: ./natsgrant/' '# must fail: TestNatsRows/held/narrow'
nats_diff natsgrant/fixture.go '// TestNatsSlow=pass 40' '// TestNatsSlow=fail 40' |
	nats_mutant natsgrant nats-fixture-slow '# package: ./natsgrant/' '# must fail: TestNatsSlow'
for outcome in Fails Skips Hangs; do
	nats_diff natsgrant/fixture.go '// TestNatsGrant=pass' '// TestNatsGrant=fail' |
		nats_mutant natsgrant "nats-fixture-baseline-${outcome,}" '# package: ./natsgrant/' "# must fail: TestNatsBaseline$outcome"
done
nats_diff natsgrant/fixture.go '// TestNatsHangs=pass' '// TestNatsHangs=hangs' |
	nats_mutant natsgrant nats-fixture-hangs '# package: ./natsgrant/' '# must fail: TestNatsHangs'
nats_diff natsgrant/fixture.go '// TestNatsWrites=pass' '// TestNatsWrites=fail 0 writes' |
	nats_mutant natsgrant nats-fixture-writes '# package: ./natsgrant/' '# must fail: TestNatsWrites'
nats_diff internal/cipher/natscallout/fixture.go '// GRANT=narrow' '// GRANT=wide' |
	nats_mutant infra/core nats-fixture-callout '# package: ./infra/core/' '# must fail: TestCalloutGrantIsNarrow'
{
	nats_diff internal/cipher/natscallout/fixture.go '// GRANT=narrow' '// GRANT=wide'
	nats_diff internal/testnats/cmd/calloutd/main.go '// BUILDS=yes' '// BUILDS=no'
} | nats_mutant infra/core nats-fixture-calloutd-breaks '# package: ./infra/core/' '# must fail: TestCalloutGrantIsNarrow'

export FIXTURE_RUNS="$work/runs" FIXTURE_NATS_RUNS="$work/nats-runs" FIXTURE_BUILDS="$work/builds" FIXTURE_TMP="$work"
unset AIRLOCK_MUTANT_RUN_TIMEOUT AIRLOCK_MUTANT_BASELINE_TIMEOUT AIRLOCK_PROXY_TEST_PROTOCOL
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

cat >"$work/bin/nats.test" <<'EOF'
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
root="${PWD%%/packages/envoy/*}"
tree="$root"
case "$root" in
"$FIXTURE_TMP/airlock-mutants/original") tree=original ;;
"$FIXTURE_TMP/airlock-mutants/copy") tree=copy ;;
esac
printf '%s ./%s/ %s %s\n' "$tree" "${PWD#"$root"/packages/envoy/}" "$run" "$deadline" >>"$FIXTURE_NATS_RUNS"
name="$(sed 's|\$/^|/|g; s|^\^||; s|\$$||' <<<"$run")"
outcome="$(sed -n "s|^// $name=||p" fixture.go)"
if [[ -z "$outcome" ]]; then
	printf 'testing: warning: no tests to run\nPASS\n'
	exit 0
fi
read -r verdict seconds writes <<<"$outcome"
seconds="${seconds:-0}"
IFS=/ read -ra levels <<<"$name"
path=""
for level in "${levels[@]}"; do
	path="${path:+$path/}$level"
	echo "=== RUN   $path"
done
if [[ "$verdict" == hangs || "${deadline%s}" -lt "$seconds" ]]; then
	printf 'panic: test timed out after %s\n\trunning tests:\n\t\t%s (%s)\n' "$deadline" "$name" "$deadline"
	exit 2
fi
if [[ "$verdict" == callout ]]; then
	# The calloutd cmdtest starts is the one the manifest names under TEST_SRCDIR. With none, the
	# stand-in gives no verdict, so a run that misses it never reads as a catch.
	calloutd="${TEST_SRCDIR:-}/.test-bin/calloutd"
	if [[ "${ENVOY_TEST_BINARIES:-}" != '{"command":"calloutd","binaries":[{"flags":[],"path":".test-bin/calloutd"}]}' ||
		-z "${TEST_SRCDIR:-}" || ! -x "$calloutd" ]]; then
		printf 'panic: no calloutd: ENVOY_TEST_BINARIES=%s TEST_SRCDIR=%s\n' "${ENVOY_TEST_BINARIES:-}" "${TEST_SRCDIR:-}"
		exit 2
	fi
	verdict=fail
	if [[ "$("$calloutd")" == *" grant=narrow" ]]; then
		verdict=pass
	fi
fi
if [[ "$writes" == writes ]]; then
	: >stray.txt
fi
word=PASS
case "$verdict" in
fail) word=FAIL ;;
skip)
	word=SKIP
	echo "    fixture_test.go:1: the stand-in skips"
	;;
esac
indent=""
path=""
for level in "${levels[@]}"; do
	path="${path:+$path/}$level"
	shown="$word"
	if [[ "$path" != "$name" && "$word" == SKIP ]]; then
		shown=PASS
	fi
	printf '%s--- %s: %s (%s.00s)\n' "$indent" "$shown" "$path" "$seconds"
	indent="$indent    "
done
if [[ "$word" == FAIL ]]; then
	echo FAIL
	exit 1
fi
echo PASS
EOF
chmod +x "$work/bin/nats.test"

cat >"$work/bin/go" <<'EOF'
#!/usr/bin/env bash
root="${PWD%%/packages/envoy*}"
tree="$root"
case "$root" in
"$FIXTURE_TMP/airlock-mutants/original") tree=original ;;
"$FIXTURE_TMP/airlock-mutants/copy") tree=copy ;;
esac
# go refuses a package of a module nested below the one it runs in.
in_module() { # <package>
	local dir=. part parts
	if [[ "${GOWORK:-}" != off || ! -f go.mod ]]; then
		echo "stand-in go: run from a module's root with GOWORK=off, not from $PWD" >&2
		return 1
	fi
	IFS=/ read -ra parts <<<"${1#./}"
	for part in "${parts[@]}"; do
		dir="$dir/$part"
		if [[ -f "$dir/go.mod" ]]; then
			echo "main module does not contain package $1" >&2
			return 1
		fi
	done
	[[ -d "$1" ]] || { echo "stand-in go: no package $1 in $PWD" >&2; return 1; }
}
if [[ "$1" == build && "$2" == -o && "$4" == ./internal/testnats/cmd/calloutd ]]; then
	in_module "$4" || exit 1
	if grep -Fxq '// BUILDS=no' "$4/main.go"; then
		echo "$4/main.go:3:1: syntax error: the stand-in's calloutd does not build" >&2
		exit 1
	fi
	grant="$(sed -n 's|^// GRANT=||p' internal/cipher/natscallout/fixture.go)"
	printf 'calloutd %s grant=%s\n' "$tree" "$grant" >>"$FIXTURE_BUILDS"
	printf '#!/usr/bin/env bash\necho "calloutd root=%s grant=%s"\n' "$root" "$grant" >"$3" && chmod +x "$3"
	exit
fi
[ "$1" = test ] || { echo "stand-in go: only go test and calloutd's go build are answered, not $*" >&2; exit 2; }
shift
if [[ "$1" == -c && "$2" == -o ]]; then
	in_module "$4" || exit 1
	binary=fixture.test
	if grep -Fxq '// nats fixture' "$4/fixture.go"; then
		binary=nats.test
		printf 'test %s %s %s\n' "$tree" "${PWD#"$root"/}" "$4" >>"$FIXTURE_BUILDS"
	fi
	cp "$(dirname "$0")/$binary" "$3"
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
check_log() { # <label> <log file> <want log>
	local actual status=0
	actual="$(<"$2")"
	[[ "$actual" == "$3" ]] || status=1
	check "$1" 0 "$3" "$actual" "$status"
}
check_runs() { # <label> <want run log>
	check_log "$1" "$FIXTURE_RUNS" "$2"
}
# refused passes when the run exits <want exit> and one line of the script's own, the lines that
# begin `airlock-mutants: `, names each identifier: a shell's own `flock: command not found` names
# flock too.
refused() { # <label> <want exit> <run's output> <run's exit> <identifier>...
	local line id named=false
	while [[ "$named" == false ]] && IFS= read -r line; do
		[[ "$line" == "airlock-mutants: "* ]] || continue
		named=true
		for id in "${@:5}"; do
			[[ "$line" == *"$id"* ]] || named=false
		done
	done <<<"$3"
	if [[ "$4" == "$2" && "$named" == true ]]; then
		printf 'PASS: %s\n' "$1"
	else
		printf 'FAIL: %s — exit %s (want %s, and a line airlock-mutants: naming %s); output:\n%s\n' "$1" "$4" "$2" "${*:5}" "$3"
		failures=$((failures + 1))
	fi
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

: >"$FIXTURE_NATS_RUNS"
out="$(run "" nats-fixture-caught)"
status=$?
check "a nats-* mutant its named test catches is caught" 0 \
	"PASS: nats-fixture-caught — caught by each test it names: ./natsgrant/ TestNatsGrant" "$out" $status
check "a nats-* mutant prints its named test's baseline" 0 "BASELINE: ./natsgrant/ TestNatsGrant 0" "$out" $status
check "a nats-* mutant's patched run takes the 90s minimum over a short baseline" 0 \
	"DEADLINE: ./natsgrant/ TestNatsGrant 90s" "$out" $status
check_log "a nats-* mutant's test runs on the original under the baseline deadline, then on the patched copy" \
	"$FIXTURE_NATS_RUNS" $'original ./natsgrant/ ^TestNatsGrant$ 1800s\ncopy ./natsgrant/ ^TestNatsGrant$ 90s'

out="$(run "" nats-fixture-missed)"
check "a nats-* mutant its named test does not catch fails the run" 1 \
	"FAIL: nats-fixture-missed — not caught by every test it names: ./natsgrant/ TestNatsHole (passed)" "$out" $?

out="$(run "" nats-fixture-no-package)"
check "a nats-* mutant whose header names no package is refused" 2 \
	"airlock-mutants: nats-fixture-no-package: the patch header names no package" "$out" $?

out="$(run "" nats-fixture-package-without-test)"
check "a nats-* mutant whose package names no test is refused" 2 \
	"airlock-mutants: nats-fixture-package-without-test: the patch header's '# package: ./natsgrant/' names no test" "$out" $?

out="$(run "" nats-fixture-twice)"
check "two nats-* patches of one name are refused" 2 "airlock-mutants: two patches are named nats-fixture-twice" "$out" $?

out="$(AIRLOCK_MUTANT_BASELINE_TIMEOUT=soon run "" nats-fixture-caught)"
check "an invalid baseline deadline exits 2" 2 "invalid AIRLOCK_MUTANT_BASELINE_TIMEOUT soon" "$out" $?

out="$(run "" nats-fixture-misspelt-line)"
refused "a nats-* mutant whose header holds a line of another form is refused, naming the patch and that line" 2 \
	"$out" $? nats-fixture-misspelt-line '# must-fail: TestNatsHole'

out="$(run "" nats-fixture-other-title)"
refused "a nats-* mutant whose first line names another patch is refused, naming the patch and that line" 2 \
	"$out" $? nats-fixture-other-title '# nats-fixture-caught: the title of another patch.'

: >"$FIXTURE_BUILDS"
: >"$FIXTURE_NATS_RUNS"
mkdir -p "$work/airlock-mutants/original"
: >"$work/airlock-mutants/original/held"
exec {held}>"$work/airlock-mutants.lock"
flock -n "$held"
out="$(run "" nats-fixture-caught)"
status=$?
exec {held}>&-
refused "a nats-* run while another holds the lock exits 2, naming the lock" 2 "$out" $status \
	"$work/airlock-mutants.lock"
check_log "a nats-* run while another holds the lock builds nothing" "$FIXTURE_BUILDS" ""
check_log "a nats-* run while another holds the lock runs no test" "$FIXTURE_NATS_RUNS" ""
kept=0
[[ -e "$work/airlock-mutants/original/held" ]] || kept=1
check "a nats-* run while another holds the lock leaves the trees of the run that holds it" 0 "" "" $kept
rm -rf -- "$work/airlock-mutants"

# The stand-ins and the host tools the script runs before its lock, with no flock beside them.
mkdir -p "$work/no-flock"
for tool in dirname timeout diff patch git; do
	if tool_path="$(command -v "$tool")"; then
		ln -s "$tool_path" "$work/no-flock/$tool"
	fi
done
out="$(env -u BROKER_TEST_DATABASE_URL PATH="$work/bin:$work/no-flock" TMPDIR="$work" "$BASH" "$envoy/scripts/airlock-mutants.sh" nats-fixture-caught 2>&1)"
refused "a nats-* run with no flock on PATH exits 2, naming flock" 2 "$out" $? flock

: >"$FIXTURE_BUILDS"
out="$(run "" nats-fixture-two-packages)"
check "a nats-* mutant naming tests of two packages is caught when both fail" 0 \
	"PASS: nats-fixture-two-packages — caught by each test it names: ./natsgrant/ TestNatsGrant, ./infra/routes/ TestRoutes" "$out" $?
check_log "a package under ./infra/ is built from the infra module, unpatched and patched" "$FIXTURE_BUILDS" \
	$'test original packages/envoy ./natsgrant/\ntest original packages/envoy/infra ./routes/\ntest copy packages/envoy ./natsgrant/\ntest copy packages/envoy/infra ./routes/'

out="$(run "" nats-fixture-two-packages-one-missed)"
check "a nats-* mutant naming tests of two packages is a hole when one passes" 1 \
	"FAIL: nats-fixture-two-packages-one-missed — not caught by every test it names: ./infra/routes/ TestRoutes (passed)" "$out" $?

: >"$FIXTURE_NATS_RUNS"
out="$(run "" nats-fixture-subtest nats-fixture-subtest-two-levels)"
check "a subtest of one level and one of two levels are caught by their indented verdicts" 0 "2 mutants, each caught" "$out" $?
check_log "each level of a subtest's name is anchored in -test.run" "$FIXTURE_NATS_RUNS" \
	$'original ./natsgrant/ ^TestNatsRows$/^narrow$ 1800s\ncopy ./natsgrant/ ^TestNatsRows$/^narrow$ 90s\noriginal ./natsgrant/ ^TestNatsRows$/^held$/^narrow$ 1800s\ncopy ./natsgrant/ ^TestNatsRows$/^held$/^narrow$ 90s'

: >"$FIXTURE_NATS_RUNS"
out="$(run "" nats-fixture-caught nats-fixture-caught)"
status=$?
check "a nats-* mutant named twice is caught twice" 0 "2 mutants, each caught" "$out" $status
baselines="$(grep -c '^BASELINE: ./natsgrant/ TestNatsGrant ' <<<"$out")"
once=0
[[ "$baselines" == 1 ]] || once=1
check "a baseline named twice prints its line once" 0 "1" "$baselines" $once
check_log "a baseline named twice runs once" "$FIXTURE_NATS_RUNS" \
	$'original ./natsgrant/ ^TestNatsGrant$ 1800s\ncopy ./natsgrant/ ^TestNatsGrant$ 90s\ncopy ./natsgrant/ ^TestNatsGrant$ 90s'

: >"$FIXTURE_NATS_RUNS"
out="$(AIRLOCK_MUTANT_RUN_TIMEOUT=31s run "" nats-fixture-slow)"
status=$?
check "a baseline longer than the patched run's minimum deadline still qualifies" 0 "PASS: nats-fixture-slow" "$out" $status
check "the slow baseline prints its 40 seconds" 0 "BASELINE: ./natsgrant/ TestNatsSlow 40" "$out" $status
check "the patched run's deadline is twice the baseline plus 30s" 0 "DEADLINE: ./natsgrant/ TestNatsSlow 110s" "$out" $status
check_log "the slow test runs under the baseline deadline, then under the sized one" "$FIXTURE_NATS_RUNS" \
	$'original ./natsgrant/ ^TestNatsSlow$ 1800s\ncopy ./natsgrant/ ^TestNatsSlow$ 110s'

out="$(AIRLOCK_MUTANT_BASELINE_TIMEOUT=35s run "" nats-fixture-slow)"
check "a baseline past AIRLOCK_MUTANT_BASELINE_TIMEOUT leaves the mutant UNKNOWN" 3 \
	"UNKNOWN: nats-fixture-slow — its named tests fail without the mutant: ./natsgrant/ TestNatsSlow (no verdict: its deadline or a kill ended it)" "$out" $?

for outcome in "fails failed" "skips skipped" "hangs no verdict: its deadline or a kill ended it"; do
	read -r name result <<<"$outcome"
	out="$(run "" "nats-fixture-baseline-$name")"
	check "a baseline that $name leaves the mutant UNKNOWN" 3 \
		"UNKNOWN: nats-fixture-baseline-$name — its named tests fail without the mutant: ./natsgrant/ TestNatsBaseline${name^} ($result)" "$out" $?
done

out="$(run "" nats-fixture-hangs)"
check "a patched run with no verdict leaves the mutant UNKNOWN, never caught" 3 \
	"UNKNOWN: nats-fixture-hangs — a test it names gave no verdict: ./natsgrant/ TestNatsHangs (no verdict: its deadline or a kill ended it)" "$out" $?

: >"$FIXTURE_BUILDS"
out="$(run "" nats-fixture-callout)"
check "an ./infra/core/ test reaches the calloutd its own patched tree built" 0 \
	"PASS: nats-fixture-callout — caught by each test it names: ./infra/core/ TestCalloutGrantIsNarrow" "$out" $?
check_log "calloutd is built in the unpatched and the patched tree before their test binaries" "$FIXTURE_BUILDS" \
	$'calloutd original grant=narrow\ntest original packages/envoy/infra ./core/\ncalloutd copy grant=wide\ntest copy packages/envoy/infra ./core/'

out="$(run "" nats-fixture-calloutd-breaks)"
check "a calloutd that does not build from the patched copy leaves the mutant UNKNOWN, never caught" 3 \
	"UNKNOWN: nats-fixture-calloutd-breaks — calloutd did not build from the patched copy" "$out" $?

out="$(run "" nats-fixture-writes)"
status=$?
check "a patched copy that is not the unpatched tree once the patch is reversed fails the run" 1 \
	"FAIL: nats-fixture-writes — the copy is not the unpatched tree once the patch is reversed" "$out" $status
check "the line names what differs" 1 "natsgrant: stray.txt" "$out" $status

if [ "$failures" -gt 0 ]; then
	printf '%d check(s) of airlock-mutants.sh failed\n' "$failures"
	exit 1
fi
printf 'every check of airlock-mutants.sh passed\n'
