#!/usr/bin/env bash
# packages/envoy/scripts/airlock-mutants.sh
#
# Proves that the airlock's tests and the Lean proofs catch a defect, which is the whole claim
# behind a model that is only as good as the test tying it to the Go functions, and behind a
# proxy whose wire handling no model covers. Each file of internal/cipher/proxyrules/testdata/mutants,
# of internal/cipher/proxy/testdata/mutants, of internal/cipher/policy/testdata/mutants and of
# internal/cipher/requests/testdata/mutants is one defect as a unified diff. For each,
# this script copies packages/envoy to a fresh directory under $TMPDIR, applies that one patch
# there with patch -p1, and requires the copy to fail:
#
#   - a Go mutant (go-*.patch) and a model mutant (lean-*.patch) each name what must catch them,
#     on their header's line `# caught-by:`. A patch with no such line, or with one that names
#     the other kind's catcher, fails the run, since a mutant whose catcher nobody wrote down can
#     be caught by anything;
#   - a Go mutant's line is `# caught-by: comparison`: it must fail the comparison, the tests
#     FuzzAirlock (over its fixed cases and the committed seed corpus),
#     TestModelAgreesOnHostShapes and TestTheModelRefusesAHostlessEntry, run as `go test -count=1
#     -run '^(FuzzAirlock|TestModelAgreesOnHostShapes|TestTheModelRefusesAHostlessEntry)$'
#     ./internal/cipher/proxyrules/` with AIRLOCK_MODEL naming the built model: a `--- FAIL:`
#     line of one of the three, not a copy that does not build;
#   - a model mutant's line is `# caught-by: lake build Airlock.<theorem>`: it must fail `lake
#     build` in the copy, with every error the build names inside a theorem of
#     Airlock/Proofs.lean and <theorem> among them, because that proof no longer holds. A build
#     that fails in another file (the model or the program around it) is a mutant that does not
#     build, and a build that passes or fails only in other theorems is one the named proof does
#     not catch; each fails the run rather than counting as caught;
#   - by default, a proxy mutant (proxy-*.patch, internal/cipher/proxy/testdata/mutants) must fail
#     the tests its own header names, one `# must fail: <Test>` line each, in both runs of the
#     package's TestMain: the run of an HTTP/1.1 client and the run of an h2-only one. It is
#     caught only when every named test ran and failed in each of the two runs: a failure of any
#     other test is not counted. A named test that passed or skipped in either run is a hole.
#     A named test that did not run (a misspelt or removed name) or ended with no verdict is refused.
#     For a run with no verdict, the line reports a deadline or kill, or says the binary ended
#     before the test gave a verdict. A patch that names no test is refused. These are the
#     defects of what the model does not cover: how a request on the wire, an HTTP/2 stream
#     among them, reaches the decision, and what the proxy carries after it.
#     If the defect affects only one protocol, add `# fails in: http/1.1` or `# fails in: h2`
#     to the header and say why. The script then requires each named test to fail in that run
#     and does not run the other protocol on the patched copy. The unpatched tests must still
#     pass in both runs. The script refuses any other value, more than one `# fails in:` line,
#     or a `# fails in:` line in a policy or requests mutant.
#   - a policy mutant (policy-*.patch, internal/cipher/policy/testdata/mutants) is held to the same
#     rule against ./internal/cipher/policy/, in one run: every test its `# must fail: <Test>`
#     lines name must run and fail. These are defects of what the policy load fingerprints, which
#     a live grant is held to at its release.
#   - a requests mutant (requests-*.patch, internal/cipher/requests/testdata/mutants) is held to
#     the same rule against ./internal/cipher/requests/, whose tests need the Postgres
#     BROKER_TEST_DATABASE_URL names. Where it names none, the mutant is not run: its line says
#     UNKNOWN, and the run exits 3, since a mutant nobody ran is neither caught nor missed and a
#     check that reads this script must not take the run for a pass. --skip-database-mutants
#     makes that a choice: each such mutant's line says SKIPPED, the run lists them at its end,
#     and they alone no longer make it exit 3.
#   - every proxy, policy and requests mutant's named tests are run first on an unpatched copy of
#     the tree, in each run they are held to, and must pass there. One that fails there - a
#     database that refuses connections, a test already broken on the head - would read as a
#     catch once the mutant is applied, so the mutant is not run: its line says UNKNOWN ("its
#     named tests fail without the mutant"), names each test and run that did not pass, and the
#     run exits 3. A run in which no mutant ran at all exits 3 too.
#   - each named test of a proxy, policy or requests mutant runs in a test binary run of its own,
#     in each run it is held to, under a deadline of its own (-test.timeout, from
#     AIRLOCK_MUTANT_RUN_TIMEOUT, 90s by default) and a kill a minute past it. A proxy run sets
#     AIRLOCK_PROXY_TEST_PROTOCOL, so TestMain runs that one protocol alone. One go test of all the
#     named tests would not do: a row whose wait gives up in the HTTP/1.1 run spends the deadline
#     of every later named test, which then fails at once whatever the mutant does, and go test
#     kills the binary in the h2 run before that run gives a verdict, so the catch would rest on
#     the HTTP/1.1 run of the first named test alone.
#
# A mutant nothing catches is a hole in the tests or in the proofs, and this script fails on
# it. The patches are never applied to this repository: every one is applied inside the copy,
# and the run ends with jj's or git's status of the repository to show it is untouched.
#
# Usage: packages/envoy/scripts/airlock-mutants.sh [--skip-database-mutants] [<name>...]
#        with no name, every mutant of the four testdata/mutants directories; a name is a patch's
#        file name, with or without the .patch suffix (for example go-carries-value).
#
# Needs go, GNU patch or git (the patches are plain unified diffs, and `git apply -p1` applies
# them where patch is not installed), coreutils timeout for the proxy, policy and requests
# mutants, and, for the model mutants, lake from the Lean toolchain this environment names
# (ELAN_HOME and PATH are taken as they are); a missing tool exits 2. The Go mutants need the
# built model, at AIRLOCK_MODEL where it is set (a relative path is taken from the directory the
# script starts in), else at lean/.lake/build/bin/airlock-model, where `lake build` in the model's
# directory writes it; the proxy, policy and requests mutants need none. One PASS:, FAIL:, UNKNOWN: or
# SKIPPED: line per mutant; the exit is 1 when any mutant was not caught, else 3 when any was not
# run (UNKNOWN), else 0.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENVOY_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
REPO_DIR="$(cd "$ENVOY_DIR/../.." && pwd)"
AIRLOCK_PKG_DIR="$ENVOY_DIR/internal/cipher/proxyrules"
MUTANT_DIR="$AIRLOCK_PKG_DIR/testdata/mutants"
PROXY_MUTANT_DIR="$ENVOY_DIR/internal/cipher/proxy/testdata/mutants"
POLICY_MUTANT_DIR="$ENVOY_DIR/internal/cipher/policy/testdata/mutants"
REQUESTS_MUTANT_DIR="$ENVOY_DIR/internal/cipher/requests/testdata/mutants"
MODEL="${AIRLOCK_MODEL:-$AIRLOCK_PKG_DIR/lean/.lake/build/bin/airlock-model}"
[[ "$MODEL" == /* ]] || MODEL="$PWD/$MODEL"

usage() {
	cat <<'EOF'
usage: airlock-mutants.sh [--skip-database-mutants] [<name>...]

Applies each mutant of internal/cipher/proxyrules/testdata/mutants, of
internal/cipher/proxy/testdata/mutants, of internal/cipher/policy/testdata/mutants and of
internal/cipher/requests/testdata/mutants to a copy of packages/envoy under $TMPDIR and
requires that copy to fail: a go-*.patch and a lean-*.patch must be caught by what their
`# caught-by:` line names, a go-*.patch (`comparison`) by a failure of the comparison's tests,
FuzzAirlock, TestModelAgreesOnHostShapes and TestTheModelRefusesAHostlessEntry, against the
built model (AIRLOCK_MODEL, else lean/.lake/build/bin/airlock-model), and a lean-*.patch
(`lake build Airlock.<theorem>`) by a `lake build` that fails in that theorem of
Airlock/Proofs.lean and in no other file; a proxy-*.patch, policy-*.patch or
requests-*.patch must fail every test of its package its own `# must fail: <Test>` lines name,
and is counted by those tests alone, after those tests pass on an unpatched copy; a mutant whose
tests fail there is not run, is reported UNKNOWN, and the run exits 3. By default a proxy-*.patch must fail
each of them in both runs of the proxy package's TestMain, the HTTP/1.1 one and the h2-only one,
and must pass each in both on the unpatched copy. Each named test runs in a test binary run of its
own in each run, under a deadline of its own: AIRLOCK_MUTANT_RUN_TIMEOUT, whole seconds or
minutes above 30s (90s by default). A requests-*.patch needs the Postgres
BROKER_TEST_DATABASE_URL names; without one it is not run, reported UNKNOWN, and the run exits 3.

A proxy-*.patch header can instead name the one run its defect is in: `# fails in: http/1.1`
or `# fails in: h2`. Say in the header why only that run is affected. Each named test must
still pass in both runs on the unpatched copy and must fail in the named run on the patched
copy. The script refuses any other value, more than one `# fails in:` line, or a `# fails in:`
line in a policy-*.patch or requests-*.patch. The PASS line says which runs caught the mutant.

  --skip-database-mutants   choose not to run the requests-* mutants when
                            BROKER_TEST_DATABASE_URL names no database: each is reported
                            SKIPPED and listed at the end, and they alone do not make the run
                            exit 3
  <name>                    a patch's file name, with or without the .patch suffix (for example
                            go-carries-value or proxy-connect-carried); with no name, every
                            mutant of the four directories

No patch is ever applied to this repository. It prints one PASS:, FAIL:, UNKNOWN: or SKIPPED:
line per mutant and a summary naming each mutant that was not run. It exits 1 when a mutant
was not caught, else 3 when a mutant was not run or when no mutant ran at all, else 0. It exits
2 for an AIRLOCK_MUTANT_RUN_TIMEOUT it does not take or a missing tool (go, both patch and git,
timeout for the proxy, policy and requests mutants, lake for the model mutants).
EOF
}

SKIP_DATABASE_MUTANTS=false
names=()
for arg in "$@"; do
	case "$arg" in
	-h | --help)
		usage
		exit 0
		;;
	--skip-database-mutants) SKIP_DATABASE_MUTANTS=true ;;
	-*)
		echo "airlock-mutants: unexpected option $arg" >&2
		usage >&2
		exit 2
		;;
	*) names+=("$arg") ;;
	esac
done

if ! command -v go >/dev/null 2>&1; then
	echo "airlock-mutants: go is not on PATH" >&2
	exit 2
fi
if ! command -v patch >/dev/null 2>&1 && ! command -v git >/dev/null 2>&1; then
	echo "airlock-mutants: neither patch nor git is on PATH, so no mutant can be applied" >&2
	exit 2
fi

# testwait gives up 30s before the test binary's deadline. A shorter deadline would make
# a wait give up as it begins. A row that gives up under the default fails 60s into its run.
RUN_TIMEOUT="${AIRLOCK_MUTANT_RUN_TIMEOUT-90s}"
run_seconds=0
if [[ "$RUN_TIMEOUT" =~ ^0*([0-9]+)([sm])$ && ${#BASH_REMATCH[1]} -le 10 ]]; then
	run_seconds="${BASH_REMATCH[1]}"
	if [[ "${BASH_REMATCH[2]}" == m ]]; then
		run_seconds=$((run_seconds * 60))
	fi
fi
# The upper bound is the largest whole number of seconds Go's time.Duration can hold.
if [[ $run_seconds -le 30 || $run_seconds -gt 9223372036 ]]; then
	printf 'airlock-mutants: invalid AIRLOCK_MUTANT_RUN_TIMEOUT %q: use whole seconds (s) or minutes (m), greater than 30s and at most 9223372036s\n' "$RUN_TIMEOUT" >&2
	exit 2
fi
KILL_TIMEOUT="$((run_seconds + 60))s"

# apply_patch applies one mutant inside the copy, never in the repository. GNU patch is the
# tool the patches are written for; git apply reads the same unified diff, and is what this
# script uses where patch is not installed.
apply_patch() {
	local copy="$1" patch_file="$2" log="$3"
	if command -v patch >/dev/null 2>&1; then
		patch -p1 -s --batch --forward -d "$copy" -i "$patch_file" >"$log" 2>&1
	else
		(cd "$copy" && git apply -p1 "$patch_file") >"$log" 2>&1
	fi
}

# mutant_file is the patch a mutant's name names: a proxy-*, policy-* or requests-* mutant's under
# that package's own testdata, every other under the airlock's.
mutant_file() {
	case "$1" in
	proxy-*) echo "$PROXY_MUTANT_DIR/$1.patch" ;;
	policy-*) echo "$POLICY_MUTANT_DIR/$1.patch" ;;
	requests-*) echo "$REQUESTS_MUTANT_DIR/$1.patch" ;;
	*) echo "$MUTANT_DIR/$1.patch" ;;
	esac
}

# The mutants to run: the names given, else every patch of the four testdata/mutants, in name order.
mutants=()
if [[ ${#names[@]} -gt 0 ]]; then
	for name in "${names[@]}"; do
		name="${name%.patch}"
		if [[ ! -f "$(mutant_file "$name")" ]]; then
			echo "airlock-mutants: no mutant named $name in $MUTANT_DIR, $PROXY_MUTANT_DIR, $POLICY_MUTANT_DIR or $REQUESTS_MUTANT_DIR" >&2
			exit 2
		fi
		mutants+=("$name")
	done
else
	for patch_file in "$MUTANT_DIR"/*.patch "$PROXY_MUTANT_DIR"/proxy-*.patch "$POLICY_MUTANT_DIR"/policy-*.patch "$REQUESTS_MUTANT_DIR"/requests-*.patch; do
		mutants+=("$(basename "$patch_file" .patch)")
	done
fi

# database_mutant_unrun answers whether <name> is a mutant whose tests need the Postgres
# BROKER_TEST_DATABASE_URL names, on a run where it names none.
database_mutant_unrun() {
	[[ "$1" == requests-* && -z "${BROKER_TEST_DATABASE_URL:-}" ]]
}

needs_lake=false
needs_model=false
needs_timeout=false
for name in "${mutants[@]}"; do
	case "$name" in
	lean-*) needs_lake=true ;;
	proxy-* | policy-* | requests-*) needs_timeout=true ;;
	*) needs_model=true ;;
	esac
done

if [[ "$needs_lake" == true ]] && ! command -v lake >/dev/null 2>&1; then
	echo "airlock-mutants: lake is not on PATH, so the model mutants cannot be built." >&2
	echo "  Put the Lean toolchain on PATH (ELAN_HOME/bin), or name only the go-* mutants." >&2
	exit 2
fi
if [[ "$needs_model" == true && ! -x "$MODEL" ]]; then
	echo "airlock-mutants: no built model at $MODEL" >&2
	echo "  Build it: (cd $AIRLOCK_PKG_DIR/lean && lake build)" >&2
	exit 2
fi
if [[ "$needs_timeout" == true ]] && ! command -v timeout >/dev/null 2>&1; then
	echo "airlock-mutants: coreutils timeout is not on PATH, so no named test's run can be ended at its deadline" >&2
	exit 2
fi

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/airlock-mutants.XXXXXX")"
trap 'rm -rf "$WORK_DIR"' EXIT

# copy_envoy writes a copy of packages/envoy into <dest>/packages/envoy, laid out as in the
# repository so the patches' own a/packages/envoy/... paths apply with patch -p1. A Go mutant
# takes no copy of the Lean build directory: it compares against the model this checkout
# already built, and .lake is the biggest thing in the tree.
copy_envoy() {
	local dest="$1" with_lake="$2"
	mkdir -p "$dest/packages"
	if [[ "$with_lake" == true ]]; then
		tar -C "$ENVOY_DIR" -cf - . | tar -C "$dest/packages" -xf - --one-top-level=envoy
	else
		tar -C "$ENVOY_DIR" -cf - --exclude=./internal/cipher/proxyrules/lean/.lake . |
			tar -C "$dest/packages" -xf - --one-top-level=envoy
	fi
}

# compare runs the comparison's three tests in <copy>, against <model>, and answers 0 when the
# two sides disagreed, 1 when they agreed, 2 when the tests did not run. COMPARED_FAILED is set
# to the tests of the three that failed.
compare() {
	local copy="$1" model="$2" log="$3"
	COMPARED_FAILED=""
	if (cd "$copy/packages/envoy" && GOWORK=off AIRLOCK_MODEL="$model" \
		go test -count=1 -run '^(FuzzAirlock|TestModelAgreesOnHostShapes|TestTheModelRefusesAHostlessEntry)$' \
			./internal/cipher/proxyrules/) >"$log" 2>&1; then
		return 1
	fi
	# A non-zero exit is the mutant caught only when the comparison itself failed; a copy
	# that does not build or a model that does not answer is a broken run, not a catch.
	COMPARED_FAILED="$(sed -n 's/^--- FAIL: \(FuzzAirlock\|TestModelAgreesOnHostShapes\|TestTheModelRefusesAHostlessEntry\) .*/\1/p' "$log" | sort -u | paste -sd ' ' -)"
	if [[ -n "$COMPARED_FAILED" ]]; then
		return 0
	fi
	return 2
}

# failing_seed names the first corpus seed FuzzAirlock failed on, for the PASS: line, or the
# fixed cases FuzzAirlock compares before its corpus when the failure came from one of those, or
# says FuzzAirlock passed where another of the three caught the mutant.
failing_seed() {
	local seed
	[[ " $COMPARED_FAILED " == *" FuzzAirlock "* ]] || { echo "none, FuzzAirlock passed"; return; }
	seed="$(sed -n 's|^ *--- FAIL: FuzzAirlock/\([^ ]*\).*|\1|p' "$1" | head -n 1)"
	echo "${seed:-none, but a fixed case before the corpus}"
}

# failed_proofs reads a failed `lake build` log of the copy's Lean project <lean dir> and sets
# FAILED_THEOREMS to the theorem of Airlock/Proofs.lean each error is in, once each in the order
# first named, read off the line the error names, and OUTSIDE to each error in another file. A
# mutant is caught by the build only when a proof no longer holds: an error in the model or in
# the program that runs it is a mutant that does not build, which would otherwise read as a
# catch.
failed_proofs() {
	local lean_dir="$1" log="$2" file line theorem
	FAILED_THEOREMS=""
	OUTSIDE=""
	while IFS=: read -r file line; do
		if [[ "$file" != Airlock/Proofs.lean ]]; then
			OUTSIDE="$OUTSIDE $file:$line"
			continue
		fi
		theorem="$(awk -v at="$line" 'NR > at { exit } $1 == "theorem" { name = $2 } $1 == "private" && $2 == "theorem" { name = $3 } END { print name }' "$lean_dir/$file")"
		theorem="${theorem:-(no theorem above $file:$line)}"
		case " $FAILED_THEOREMS " in
		*" $theorem "*) ;;
		*) FAILED_THEOREMS="${FAILED_THEOREMS:+$FAILED_THEOREMS }$theorem" ;;
		esac
	done < <(sed -n 's|^error: \([^:]*\):\([0-9][0-9]*\):.*|\1:\2|p' "$log")
}

# must_fail lists the tests a proxy, policy or requests mutant's header names, one
# `# must fail: <Test>` line each.
must_fail() {
	sed -n 's|^# must fail: \(Test[A-Za-z0-9_]*\)[[:space:]]*$|\1|p' "$1"
}

# build_tests compiles one copy's test binary. The caller decides whether to cache it.
build_tests() {
	local copy="$1" package="$2" bin="$3" log="$4"
	(cd "$copy/packages/envoy" && GOWORK=off go test -c -o "$bin" "$package") >"$log" 2>&1 || return 1
	[[ -x "$bin" ]]
}

# run_named_test runs <test> alone in <bin>, from its package's own directory as go test runs a
# test binary, under the run's deadline and a kill a minute past it, with
# AIRLOCK_PROXY_TEST_PROTOCOL set to <protocol>, or unset for none. It sets RESULT to what the
# test reported - failed, passed, skipped, no verdict (it began and gave none) or did not run -
# and REASON to words that say why, where there are any: for no verdict, whether go test's alarm
# or the guard's kill ended the run (the alarm's line in the log, or timeout's status 124 or 137),
# or the binary ended on its own, with its exit status. The exit code alone cannot tell a test that
# failed from a binary that timed out, crashed or never ran the test. A proxy run whose one banner
# does not name <protocol> did not run as asked, so a TestMain that ignores the variable cannot
# pass for a catch.
run_named_test() {
	local copy="$1" package="$2" bin="$3" log="$4" test="$5" protocol="$6"
	local status=0
	(
		if [[ -n "$protocol" ]]; then
			export AIRLOCK_PROXY_TEST_PROTOCOL="$protocol"
		else
			unset AIRLOCK_PROXY_TEST_PROTOCOL
		fi
		cd "$copy/packages/envoy/${package#./}" &&
			timeout -k 10s "$KILL_TIMEOUT" "$bin" -test.v -test.run "^$test\$" -test.timeout "$RUN_TIMEOUT" </dev/null
	) >"$log" 2>&1 || status=$?
	REASON=""
	if [[ -n "$protocol" ]] &&
		[[ "$(grep -a "^proxy: every rig's client speaks .* to a bound host in the run below$" "$log" || true)" != "proxy: every rig's client speaks $protocol to a bound host in the run below" ]]; then
		RESULT="did not run"
		REASON=": the binary did not run $protocol alone"
		return
	fi
	if grep -q "^--- FAIL: $test " "$log"; then
		RESULT=failed
	elif grep -q "^--- PASS: $test " "$log"; then
		RESULT=passed
	elif grep -q "^--- SKIP: $test " "$log"; then
		RESULT=skipped
	elif grep -Fxq "=== RUN   $test" "$log"; then
		RESULT="no verdict"
		# GNU timeout returns 124 when its deadline expires or 137 after SIGKILL.
		if grep -q '^panic: test timed out after' "$log" || [[ "$status" == 124 || "$status" == 137 ]]; then
			REASON=": its deadline or a kill ended it"
		else
			REASON=": the test binary ended before the test gave a verdict (exit status $status)"
		fi
	else
		RESULT="did not run"
	fi
}

# check_named_tests runs each of <tests> in each run of RUNS (a protocol, or "" for a package
# with one run) with run_named_test, and answers 0 when every run gave <expected>, 1 when one
# gave another verdict (passed, failed or skipped), and 2 when one did not run or gave no verdict.
# MISSED is set to each run that did not give <expected>, and MISSED_LOG to the log that says why:
# the first run that did not run or gave no verdict, else the first that missed.
check_named_tests() {
	local copy="$1" package="$2" tests="$3" bin="$4" logs="$5" expected="$6"
	local test protocol log run verdict=0
	mkdir -p "$logs"
	MISSED=""
	MISSED_LOG=""
	while read -r test; do
		for protocol in "${RUNS[@]}"; do
			log="$logs/$test${protocol:+.${protocol//\//-}}.log"
			run_named_test "$copy" "$package" "$bin" "$log" "$test" "$protocol"
			if [[ "$RESULT" == "$expected" ]]; then
				continue
			fi
			run=""
			if [[ -n "$protocol" ]]; then
				run=" in the $protocol run"
			fi
			MISSED="$MISSED $test ($RESULT$run$REASON)"
			case "$RESULT" in
			"did not run" | "no verdict")
				[[ "$verdict" == 2 ]] || MISSED_LOG="$log"
				verdict=2
				;;
			*)
				MISSED_LOG="${MISSED_LOG:-$log}"
				[[ "$verdict" == 2 ]] || verdict=1
				;;
			esac
		done
	done <<<"$tests"
	return "$verdict"
}

failures=0
unrun=()
skipped=()
for name in "${mutants[@]}"; do
	started=$SECONDS
	copy="$WORK_DIR/$name"
	patch_file="$(mutant_file "$name")"
	log="$WORK_DIR/$name.log"
	if [[ "$name" == proxy-* || "$name" == policy-* || "$name" == requests-* ]]; then
		# Read only the header before the unified diff. Keep whole lines, so even an empty
		# value or two identical lines cannot look like a missing or valid directive.
		fails_in="$(sed -n '/^--- /q; /^# fails in:/p' "$patch_file")"
		if [[ -n "$fails_in" && "$name" != proxy-* ]]; then
			echo "FAIL: $name — '# fails in:' is allowed only in proxy mutant headers"
			failures=$((failures + 1))
			continue
		fi
		case "$fails_in" in
		"") ;;
		'# fails in: http/1.1' | '# fails in: h2') fails_in="${fails_in#\# fails in: }" ;;
		*$'\n'*)
			echo "FAIL: $name — the patch header has more than one '# fails in:' line"
			failures=$((failures + 1))
			continue
			;;
		*)
			echo "FAIL: $name — invalid header line '$fails_in': use '# fails in: http/1.1' or '# fails in: h2'"
			failures=$((failures + 1))
			continue
			;;
		esac
		# A mutant whose tests cannot run here is set aside before anything is copied or applied.
		if database_mutant_unrun "$name"; then
			if [[ "$SKIP_DATABASE_MUTANTS" == true ]]; then
				echo "SKIPPED: $name — --skip-database-mutants: its tests need the Postgres BROKER_TEST_DATABASE_URL names, and it names none"
				skipped+=("$name")
			else
				echo "UNKNOWN: $name — not run: its tests need the Postgres BROKER_TEST_DATABASE_URL names, and it names none, so they would skip"
				unrun+=("$name")
			fi
			continue
		fi
		# RUNS is each run a named test is held to: the two protocols of the proxy package's
		# TestMain, or the one run of a package whose TestMain runs its suite once.
		RUNS=("")
		case "$name" in
		policy-*) package=./internal/cipher/policy/ ;;
		requests-*) package=./internal/cipher/requests/ ;;
		*)
			package=./internal/cipher/proxy/
			RUNS=(http/1.1 h2)
			;;
		esac
		tests="$(must_fail "$patch_file")"
		if [ -z "$tests" ]; then
			echo "FAIL: $name — the patch names no test that must fail (a '# must fail: <Test>' line), so nothing it could catch would count"
			failures=$((failures + 1))
			continue
		fi
		unpatched="$WORK_DIR/.unpatched"
		if [[ ! -d "$unpatched" ]]; then
			copy_envoy "$unpatched" false
		fi
		package_name="${package%/}"
		unpatched_bin="$unpatched/${package_name##*/}.test"
		unpatched_build_log="$unpatched_bin.build.log"
		# Cache the build log even on failure, so later mutants do not retry the build.
		if [[ ! -f "$unpatched_build_log" ]]; then
			build_tests "$unpatched" "$package" "$unpatched_bin" "$unpatched_build_log" || true
		fi
		if [[ ! -x "$unpatched_bin" ]]; then
			echo "UNKNOWN: $name — its named tests fail without the mutant: the test binary did not build; $(tail -n 3 "$unpatched_build_log" | tr '\n' ' ')"
			unrun+=("$name")
			continue
		fi
		if ! check_named_tests "$unpatched" "$package" "$tests" "$unpatched_bin" "$WORK_DIR/$name.unpatched-runs" passed; then
			echo "UNKNOWN: $name — its named tests fail without the mutant:$MISSED; $(grep -m1 -E 'connect|Error|error|panic' "$MISSED_LOG" | cut -c1-160)"
			unrun+=("$name")
			continue
		fi
		if [[ -n "$fails_in" ]]; then
			RUNS=("$fails_in")
		fi
	else
		# A Go or model mutant names its catcher in its header, before the unified diff: one
		# `# caught-by:` line, `comparison` for a Go mutant and `lake build Airlock.<theorem>` for
		# a model mutant.
		caught_by="$(sed -n '/^--- /q; s/^# caught-by: //p' "$patch_file")"
		want=comparison
		theorem=""
		if [[ "$name" == lean-* ]]; then
			want='lake build Airlock.<theorem>'
			if [[ "$caught_by" =~ ^lake\ build\ Airlock\.([A-Za-z_][A-Za-z0-9_]*)$ ]]; then
				theorem="${BASH_REMATCH[1]}"
			fi
		fi
		if [[ "$name" == lean-* && -z "$theorem" ]] || [[ "$name" != lean-* && "$caught_by" != comparison ]]; then
			echo "FAIL: $name — its patch names no catcher of its kind: its header needs one line '# caught-by: $want'${caught_by:+, not '# caught-by: ${caught_by//$'\n'/ and }'}"
			failures=$((failures + 1))
			continue
		fi
	fi
	case "$name" in
	lean-*) copy_envoy "$copy" true ;;
	*) copy_envoy "$copy" false ;;
	esac
	if ! apply_patch "$copy" "$patch_file" "$log"; then
		echo "FAIL: $name — the patch does not apply: $(head -n 3 "$log" | tr '\n' ' ')"
		failures=$((failures + 1))
		continue
	fi

	if [[ "$name" == proxy-* || "$name" == policy-* || "$name" == requests-* ]]; then
		bin="$copy/mutant.test"
		build_log="$bin.build.log"
		if ! build_tests "$copy" "$package" "$bin" "$build_log"; then
			echo "FAIL: $name — a test it names did not run: the test binary did not build; $(tail -n 3 "$build_log" | tr '\n' ' ')"
			failures=$((failures + 1))
			continue
		fi
		verdict=0
		check_named_tests "$copy" "$package" "$tests" "$bin" "$copy/runs" failed || verdict=$?
		case "$verdict" in
		0)
			runs=""
			if [[ -n "$fails_in" ]]; then
				runs=", in the $fails_in run alone (its header: fails in $fails_in)"
			elif [[ ${#RUNS[@]} -gt 1 ]]; then
				runs=", in the ${RUNS[0]} run and in the ${RUNS[1]} run"
			fi
			echo "PASS: $name — caught by each test it names$runs: $(tr '\n' ' ' <<<"$tests")($((SECONDS - started))s)"
			;;
		1)
			echo "FAIL: $name — not caught by every test it names:$MISSED ($((SECONDS - started))s)"
			failures=$((failures + 1))
			;;
		*)
			echo "FAIL: $name — a test it names did not run to a verdict:$MISSED; $(tail -n 3 "$MISSED_LOG" | tr '\n' ' ' | cut -c1-240) ($((SECONDS - started))s)"
			failures=$((failures + 1))
			;;
		esac
		# Only the unpatched binaries are run again; each mutant's own one is tens of MB.
		rm -f -- "$bin"
		continue
	fi

	if [[ "$name" == lean-* ]]; then
		lean_dir="$copy/packages/envoy/internal/cipher/proxyrules/lean"
		if (cd "$lean_dir" && lake build) >"$log" 2>&1; then
			echo "FAIL: $name — lake build passed, so Airlock.$theorem, which its line names, did not catch it ($((SECONDS - started))s)"
			failures=$((failures + 1))
			continue
		fi
		failed_proofs "$lean_dir" "$log"
		reason="$(grep -m1 -E '^error: ' "$log" | cut -c1-120)"
		if [[ -n "$OUTSIDE" ]]; then
			echo "FAIL: $name — the mutant does not build outside the proofs, at$OUTSIDE: ${reason:-see the build log}"
			failures=$((failures + 1))
		elif [[ -z "$FAILED_THEOREMS" ]]; then
			echo "FAIL: $name — lake build failed and named no line of a proof: $(tail -n 3 "$log" | tr '\n' ' ')"
			failures=$((failures + 1))
		elif [[ " $FAILED_THEOREMS " != *" $theorem "* ]]; then
			echo "FAIL: $name — lake build failed in $FAILED_THEOREMS, not in Airlock.$theorem, which its line names (${reason#error: }) ($((SECONDS - started))s)"
			failures=$((failures + 1))
		else
			echo "PASS: $name — caught by lake build at Airlock.$theorem, a proof no longer holds: $FAILED_THEOREMS (${reason#error: }) ($((SECONDS - started))s)"
		fi
		continue
	fi
	model="$MODEL"

	set +e
	compare "$copy" "$model" "$log"
	verdict=$?
	set -e
	case "$verdict" in
	0) echo "PASS: $name — caught by the comparison, $COMPARED_FAILED failed; FuzzAirlock's first failing seed: $(failing_seed "$log") ($((SECONDS - started))s)" ;;
	1)
		echo "FAIL: $name — nothing caught it: the mutated code still agrees with the model ($((SECONDS - started))s)"
		failures=$((failures + 1))
		;;
	*)
		echo "FAIL: $name — the comparison did not run: $(tail -n 3 "$log" | tr '\n' ' ')"
		failures=$((failures + 1))
		;;
	esac
done

echo
ran=$((${#mutants[@]} - ${#unrun[@]} - ${#skipped[@]}))
if [[ $failures -gt 0 ]]; then
	echo "$failures of ${#mutants[@]} mutants were not caught"
else
	echo "$ran mutants, each caught"
fi
if [[ ${#skipped[@]} -gt 0 ]]; then
	echo "skipped by --skip-database-mutants, so neither caught nor missed: ${skipped[*]}"
fi
if [[ ${#unrun[@]} -gt 0 ]]; then
	echo "UNKNOWN: ${#unrun[@]} mutant(s) not run, so neither caught nor missed: ${unrun[*]}; a requests-* mutant needs BROKER_TEST_DATABASE_URL to name a Postgres server that answers (or --skip-database-mutants to leave it out on purpose), and a mutant whose named tests fail without it needs those tests fixed first"
fi
# A run that left every mutant out, by --skip-database-mutants or for any other reason, caught
# nothing at all, which is no pass either.
if [[ $ran -eq 0 ]]; then
	echo "UNKNOWN: no mutant ran, so the run caught nothing"
fi

# Last, the assurance that this run changed nothing here: every patch was applied inside
# WORK_DIR, which the EXIT trap removes, and never in the repository. jj's status where the
# checkout is a jj repository and git's where it is a git one, such as a git worktree; neither
# decides the exit, which is the mutants' alone.
if command -v jj >/dev/null 2>&1 && jj -R "$REPO_DIR" root >/dev/null 2>&1; then
	echo "The repository itself was never patched; jj -R $REPO_DIR status --no-pager:"
	jj -R "$REPO_DIR" status --no-pager || true
elif git -C "$REPO_DIR" rev-parse --git-dir >/dev/null 2>&1; then
	echo "The repository itself was never patched; git -C $REPO_DIR status --short:"
	git -C "$REPO_DIR" status --short || true
else
	echo "The repository itself was never patched: every patch was applied under $WORK_DIR, never in $REPO_DIR."
fi

if [[ $failures -gt 0 ]]; then
	exit 1
fi
if [[ ${#unrun[@]} -gt 0 || $ran -eq 0 ]]; then
	exit 3
fi
