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
#   - a Go mutant (go-*.patch) must fail the comparison fuzz test over the committed seed
#     corpus, run as `go test -run FuzzAirlock ./internal/cipher/proxyrules/` with AIRLOCK_MODEL
#     naming the model this checkout already built, on a case the two sides disagree on. That
#     model is no part of the mutant, so a failure of the model itself (it did not start, or did
#     not answer a case: MODEL_FAILED) and a run whose bound ended it with the comparison still
#     running, which a hang of either side reads as, are no catch: the mutant's line says UNKNOWN
#     and the run exits 3;
#   - a model mutant (lean-*.patch) must fail `lake build` in the copy, because a proof no
#     longer holds, or, when it still builds, fail that same comparison against the mutated
#     model, where the mutated model's failing to start or to answer a case is a catch too, since
#     that model is the mutant. The line says which of the two caught it, and for the build, the
#     theorems of Airlock/Proofs.lean its errors are in. A build that fails in another file (the
#     model or the program around it) is a mutant that does not build, and fails the run rather
#     than counting as caught;
#   - a comparison that has no model to start (a lean-* mutant's build that passed and wrote no
#     executable airlock-model, or a path that names no executable file) is not run, and one that
#     testprereq.Require failed for want of its model, whose `--- FAIL: FuzzAirlock` line follows
#     that prerequisite's line before any case reached the model, compared nothing: either
#     mutant's line says UNKNOWN and the run exits 3, since it is neither caught nor missed;
#   - a proxy mutant (proxy-*.patch, internal/cipher/proxy/testdata/mutants) must fail the
#     tests its own header names, one `# must fail: <Test>` line each, run as
#     `go test -run '^(<Test>|...)$' ./internal/cipher/proxy/`, which runs each once with
#     an HTTP/1.1 client and once with an h2-only one. It is caught only when every named test ran
#     and failed: a failure of any other test is not counted, a named test that passed is a hole,
#     a named test that did not run (a misspelt or removed name) is refused, and a patch that names
#     no test is refused. These are the defects of what the model does not cover: how a request on
#     the wire, an HTTP/2 stream among them, reaches the decision, and what the proxy carries
#     after it.
#   - a policy mutant (policy-*.patch, internal/cipher/policy/testdata/mutants) is held to the same
#     rule against `go test -run '^(<Test>|...)$' ./internal/cipher/policy/`: every test its
#     `# must fail: <Test>` lines name must run and fail. These are defects of what the policy
#     load fingerprints, which a live grant is held to at its release.
#   - a requests mutant (requests-*.patch, internal/cipher/requests/testdata/mutants) is held to
#     the same rule against ./internal/cipher/requests/, whose tests need the Postgres
#     BROKER_TEST_DATABASE_URL names. Where it names none, the mutant is not run: its line says
#     UNKNOWN, and the run exits 3, since a mutant nobody ran is neither caught nor missed and a
#     check that reads this script must not take the run for a pass. --skip-database-mutants
#     makes that a choice: each such mutant's line says SKIPPED, the run lists them at its end,
#     and they alone no longer make it exit 3.
#   - every proxy, policy and requests mutant's named tests are run first on an unpatched copy of
#     the tree and must pass there. One that fails there - a database that refuses connections,
#     a test already broken on the head - would read as a catch once the mutant is applied, so
#     the mutant is not run: its line says UNKNOWN ("its named tests fail without the mutant"),
#     and the run exits 3. A run in which no mutant ran at all exits 3 too.
#
# A mutant nothing catches is a hole in the tests or in the proofs, and this script fails on
# it. The patches are never applied to this repository: every one is applied inside the copy,
# and the run ends with jj's or git's status of the repository to show it is untouched.
#
# Usage: packages/envoy/scripts/airlock-mutants.sh [--skip-database-mutants] [<name>...]
#        with no name, every mutant of the four testdata/mutants directories; a name is a patch's
#        file name, with or without the .patch suffix (for example go-carries-value).
#
# Every go test here runs under .github/scripts/go-test.sh, with its retry off: a run against a
# mutant is expected to fail, so a rerun would only run the failure again. So it needs go,
# gotestsum and jq (go-test.sh reads each run's events with jq), GNU patch or git (the patches
# are plain unified diffs, and `git apply -p1` applies them where patch is not installed), and,
# for the model mutants, lake from the Lean toolchain this environment names (ELAN_HOME and PATH
# are taken as they are); a missing tool exits 2. The Go mutants need the built model, and the
# proxy, policy and requests mutants need neither. One PASS:, FAIL:, UNKNOWN: or SKIPPED: line
# per mutant; the exit is 1 when any mutant was not caught, else 3 when any was not run
# (UNKNOWN), else 0.
#
# Each of those go tests keeps its test2json events in a file of its own:
# airlock-mutants-<mutant>.jsonl for the mutant's own run of the tests it names,
# airlock-mutants-<mutant>.baseline.jsonl for the unmutated run of the same tests and
# airlock-mutants-<mutant>.compare.jsonl for the comparison fuzz test. They go to
# $RUNNER_TEMP/go-test-events where RUNNER_TEMP is set, as on a runner, so that the airlock-lean
# job's step "Upload the go test events" keeps them with the job's other events, and under
# WORK_DIR, which the EXIT trap removes, elsewhere.
#
# Every go test here takes a -timeout of its own, so a mutant that makes a test wait is caught in
# seconds rather than at go test's default ten minutes: in the every-job run 46281141696 two proxy
# mutants took 669 s and 668 s that way, and the step was cancelled at the job's 30 minutes, past
# the 18 minutes R2 gives a job (dispatch://INFRA-5796). A proxy, policy or requests mutant's run
# is bounded by its own unmutated run, the one baseline_passes makes of the same named tests:
# their time there, TIMEOUT_MULTIPLE times over, plus WAIT_MARGIN for the waits of
# internal/testwait, and never below TIMEOUT_FLOOR. The comparison fuzz test has no unmutated run
# here to read a time off, so its bound is TIMEOUT_FLOOR, sixty times the second that run takes.
# A test still running when the bound ends the binary counts as a test the mutant made fail: go
# test's alarm panics and names each test that was running, and prints no `--- FAIL:` line for
# it. A named test that had not started by then did not run, and the mutant's line says so. A Go
# mutant's comparison is the exception: a hang there may be this checkout's own model's, so that
# mutant is UNKNOWN (above).
#
# The `airlock-lean` job of ci.yaml runs it, in a step behind the airlock_mutants filter, so it
# runs only when the airlock's own files change.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENVOY_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
REPO_DIR="$(cd "$ENVOY_DIR/../.." && pwd)"
AIRLOCK_PKG_DIR="$ENVOY_DIR/internal/cipher/proxyrules"
MUTANT_DIR="$AIRLOCK_PKG_DIR/testdata/mutants"
PROXY_MUTANT_DIR="$ENVOY_DIR/internal/cipher/proxy/testdata/mutants"
POLICY_MUTANT_DIR="$ENVOY_DIR/internal/cipher/policy/testdata/mutants"
REQUESTS_MUTANT_DIR="$ENVOY_DIR/internal/cipher/requests/testdata/mutants"
MODEL="$AIRLOCK_PKG_DIR/lean/.lake/build/bin/airlock-model"
GO_TEST="$REPO_DIR/.github/scripts/go-test.sh"
# Every run against a mutant is expected to fail, so none takes the merge group's retry.
export GO_TEST_RETRY=off

# The bound every go test here takes, in seconds. WAIT_MARGIN is the span the waits of
# internal/testwait give up before the test binary's deadline (testwait.margin): a -timeout at or
# below it leaves no test room to wait, and such a wait gives up as it begins, because the moment
# GiveUpAt names has passed (internal/testwait/testwait.go, and remaining.go's spent for the waits
# that take a spare), which would read as a catch for any mutant, so no bound here is that low.
# TIMEOUT_FLOOR leaves a wait that much room again; it is the bound of a run with no unmutated
# time to read, and the floor under every bound read from one. TIMEOUT_MULTIPLE is how many times
# its unmutated time a mutant's run may take before its bound ends it.
WAIT_MARGIN=30
TIMEOUT_FLOOR=60
TIMEOUT_MULTIPLE=5
# The comparison fuzz test runs in a mutant's copy alone - no unmutated copy of it is run here -
# so its bound is the floor: the run takes about a second in CI (the airlock-lean job's own
# comparison step takes 8 s, its compile included, which a -timeout does not count).
COMPARE_TIMEOUT="${TIMEOUT_FLOOR}s"

usage() {
	cat <<'EOF'
usage: airlock-mutants.sh [--skip-database-mutants] [<name>...]

Applies each mutant of internal/cipher/proxyrules/testdata/mutants, of
internal/cipher/proxy/testdata/mutants, of internal/cipher/policy/testdata/mutants and of
internal/cipher/requests/testdata/mutants to a copy of packages/envoy under $TMPDIR and
requires that copy to fail: a go-*.patch must fail the comparison fuzz test over the committed
seed corpus, a lean-*.patch must fail `lake build` in a theorem of Airlock/Proofs.lean, because
a proof no longer holds (an error in any other file fails the run), or that
same comparison against the mutated model, and a proxy-*.patch, policy-*.patch or
requests-*.patch must fail every test of its package its own `# must fail: <Test>` lines name,
and is counted by those tests alone, after those tests pass on an unpatched copy; a mutant whose
tests fail there is not run, is reported UNKNOWN, and the run exits 3. A requests-*.patch needs
the Postgres BROKER_TEST_DATABASE_URL names; without one it is not run, reported UNKNOWN, and
the run exits 3. So is a go-*.patch or lean-*.patch whose comparison has no executable model to
start, or fails for want of one (testprereq.Require's prerequisite line), and a go-*.patch whose
comparison fails in this checkout's own model (it does not start or answer a case, or the run
times out) rather than on a case the two sides disagree on.

Each go test here runs under a -timeout of its own, so a mutant that makes a test wait reads as
caught in seconds rather than at go test's default ten minutes: a mutant's run is bounded by the
unmutated run of the same tests, five times its time there with half a minute for the waits of
internal/testwait, and the comparison fuzz test, which has no unmutated run here, by a minute.

  --skip-database-mutants   choose not to run the requests-* mutants when
                            BROKER_TEST_DATABASE_URL names no database: each is reported
                            SKIPPED and listed at the end, and they alone do not make the run
                            exit 3
  <name>                    a patch's file name, with or without the .patch suffix (for example
                            go-carries-value or proxy-connect-carried); with no name, every
                            mutant of the four directories

No patch is ever applied to this repository. It prints one PASS:, FAIL:, UNKNOWN: or SKIPPED:
line per mutant and a summary naming each mutant that was not run. It exits 1 when a mutant
was not caught, else 3 when a mutant was not run or when no mutant ran at all, else 0, and 2
when go, gotestsum, jq, lake or both patch and git are missing.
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
if ! command -v gotestsum >/dev/null 2>&1; then
	echo "airlock-mutants: gotestsum is not on PATH (.github/actions/install-gotestsum installs it), and every go test here runs under .github/scripts/go-test.sh" >&2
	exit 2
fi
if ! command -v jq >/dev/null 2>&1; then
	echo "airlock-mutants: jq is not on PATH, and .github/scripts/go-test.sh, which every go test here runs under, reads each run's events with it" >&2
	exit 2
fi
if ! command -v patch >/dev/null 2>&1 && ! command -v git >/dev/null 2>&1; then
	echo "airlock-mutants: neither patch nor git is on PATH, so no mutant can be applied" >&2
	exit 2
fi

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
for name in "${mutants[@]}"; do
	case "$name" in
	lean-*) needs_lake=true ;;
	proxy-* | policy-* | requests-*) ;;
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

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/airlock-mutants.XXXXXX")"
trap 'rm -rf "$WORK_DIR"' EXIT

# events_jsonfile names the file one go test keeps its test2json events in, GO_TEST_JSONFILE for
# .github/scripts/go-test.sh. <run> says which mutant made the run and which of its runs it was,
# so no two go tests of one run of this script share a file.
events_jsonfile() { # <run>
	echo "${RUNNER_TEMP:-$WORK_DIR}/go-test-events/airlock-mutants-$1.jsonl"
}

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

# ALARM_PANIC matches the line go test's alarm panics with when a test binary passes its -timeout.
ALARM_PANIC='^panic: test timed out after '
# alarm_fired reports whether go test's alarm ended the run in <log>: the panic a test binary
# past its -timeout dies in.
alarm_fired() { # <log>
	grep -qE -- "$ALARM_PANIC" "$1"
}

# timed_out reports whether go test's alarm ended the run in <log> with <test>, or a subtest of
# it, still running: the test binary passed its -timeout, and the panic it dies in lists each
# test that was running then (testing, M.startAlarm). No `--- FAIL: <test>` line is printed for
# such a test, because the binary dies before its result line, so a run read by those lines alone
# would take a test the mutant made wait for one it left passing. A named test that had not
# started prints nothing at all, and still reads as one that did not run. The time beside a
# running test is a time.Duration rounded to the second, which reads `1m5s` past a minute.
timed_out() { # <log> <test>
	alarm_fired "$1" &&
		grep -qE "^[[:space:]]+$2(/[^[:space:]]+)? \(([0-9]+h)?([0-9]+m)?[0-9]+(\.[0-9]+)?s\)\$" "$1"
}

# PREREQUISITE_MISSING matches the line testprereq.Require (packages/envoy/testprereq) fails a
# test with under GITHUB_ACTIONS=true when what the test needs is missing, as FuzzAirlock's
# requireModel does without a model. The test's `--- FAIL:` line follows it, though no case was
# compared.
PREREQUISITE_MISSING="a prerequisite that ci\.yaml's .* job must give on GitHub Actions is missing"
# DISAGREED is the line airlock_fuzz_test.go's compare fails a case with when the model answered
# and Go answered otherwise. MODEL_FAILED matches the lines it fails FuzzAirlock with when the
# model itself failed instead: it did not start (leanModel), or a case could not be written to
# it, its answer could not be read or parsed, or it could not parse the case (model.ask).
DISAGREED='Go and the Lean model disagree'
MODEL_FAILED='^[[:space:]]*airlock_fuzz_test\.go:[0-9]+: (start lean model |write to model: |read from model: |model answer |model could not parse case )'

# compare runs the comparison fuzz test over the seed corpus in <copy>, against <model>, under
# COMPARE_TIMEOUT, and answers 0 when the comparison failed on a case, 1 when the two sides
# agreed, 2 when the test did not run, 3 when testprereq.Require failed it for want of its model,
# before any case reached the model, and 4 when it failed in the model itself (MODEL_FAILED) or
# its bound ended the run with the comparison still running, with no case the two sides
# disagreed on. Its go test runs under go-test.sh, with the package written out, so a reader of
# what this script runs reads the package it tests.
compare() {
	local copy="$1" model="$2" log="$3"
	if (
		cd "$copy/packages/envoy" || exit 2
		GO_TEST_JSONFILE="$(events_jsonfile "$(basename "$copy").compare")"
		export GOWORK=off AIRLOCK_MODEL="$model" GO_TEST_JSONFILE
		"$GO_TEST" go test -count=1 -timeout "$COMPARE_TIMEOUT" -run FuzzAirlock ./internal/cipher/proxyrules/
	) >"$log" 2>&1; then
		return 1
	fi
	# A run testprereq.Require failed for want of the model prints the same `--- FAIL:` line a
	# disagreement does, so it is read first: no case reached the model, and it is no catch. A
	# case the two sides disagreed on is a catch whatever else the run printed. A failure of the
	# model itself, or a run its bound ended with the comparison still running (which the alarm's
	# panic names and no `--- FAIL:` line says, timed_out), is 4, which the caller reads by the
	# mutant: a lean-* mutant's model is the mutated one, so its failing to start, to answer a case
	# or to answer in time is a catch, while a go-* mutant's is this checkout's own, so it is no
	# catch of the mutant. Any other failure of the comparison (Go's side failing a case) is a
	# catch, and a copy that does not build is a broken run, not a catch.
	if grep -qE -- "$PREREQUISITE_MISSING" "$log"; then
		return 3
	fi
	if grep -qF -- "$DISAGREED" "$log"; then
		return 0
	fi
	if grep -qE -- "$MODEL_FAILED" "$log" || timed_out "$log" FuzzAirlock; then
		return 4
	fi
	if grep -q -- '--- FAIL: FuzzAirlock' "$log"; then
		return 0
	fi
	return 2
}

# first_line <ERE> <log>: <log>'s first line the ERE matches, unindented and cut to 200 characters.
first_line() { grep -m1 -E -- "$1" "$2" | sed 's/^[[:space:]]*//' | cut -c1-200; }

# model_failure prints the line of <log> that shows the model failing: the first MODEL_FAILED
# matches, else the panic of the alarm that ended the run.
model_failure() { # <log>
	first_line "$MODEL_FAILED" "$1" || first_line "$ALARM_PANIC" "$1"
}

# failing_seed names the first corpus seed the comparison failed on, for the PASS: line, or the
# fixed cases FuzzAirlock compares before its corpus when the failure came from one of those.
failing_seed() {
	local seed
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
		theorem="$(awk -v at="$line" 'NR > at { exit } /^theorem / { name = $2 } END { print name }' "$lean_dir/$file")"
		theorem="${theorem:-(no theorem above $file:$line)}"
		case " $FAILED_THEOREMS " in
		*" $theorem "*) ;;
		*) FAILED_THEOREMS="${FAILED_THEOREMS:+$FAILED_THEOREMS }$theorem" ;;
		esac
	done < <(sed -n 's|^error: \([^:]*\):\([0-9][0-9]*\):.*|\1:\2|p' "$log")
}

# must_fail is the tests a proxy or policy mutant's header names, one `# must fail: <Test>` line
# each, one per output line.
must_fail() {
	sed -n 's|^# must fail: \(Test[A-Za-z0-9_]*\)[[:space:]]*$|\1|p' "$1"
}

# named_go_test runs the named tests of one package of the Go module at the current directory,
# under go-test.sh, with the jsonfile <jsonfile> and the bound <-timeout>. One line per package,
# each with the package path written out: a reader of what this script runs
# (check-ci-filters.sh's reducer, which cannot reduce a package in a variable) reads the three
# packages a mutant's tests are in.
named_go_test() { # <package> <-run pattern> <jsonfile> <-timeout>
	export GO_TEST_JSONFILE="$3"
	local timeout="$4"
	case "$1" in
	./internal/cipher/proxy/)
		"$GO_TEST" go test -count=1 -timeout "$timeout" -run "$2" ./internal/cipher/proxy/
		;;
	./internal/cipher/policy/)
		"$GO_TEST" go test -count=1 -timeout "$timeout" -run "$2" ./internal/cipher/policy/
		;;
	./internal/cipher/requests/)
		"$GO_TEST" go test -count=1 -timeout "$timeout" -run "$2" ./internal/cipher/requests/
		;;
	*)
		echo "airlock-mutants: no go test line for the package $1" >&2
		return 2
		;;
	esac
}

# named_tests runs <tests>, the named tests of a proxy, policy or requests mutant, in <package>
# of <copy> under the bound <timeout>, and answers 0 when every one of them ran and failed, 1
# when one of them passed, 2 when one of them did not run - a copy that does not build, or a name
# no test of the suite has. MISSED is set to the ones that passed or did not run, and TIMED_OUT
# to that bound where it ended the run, else the empty string. A test still running when
# the bound ends the binary counts as one the mutant made fail (timed_out), since go test prints
# no `--- FAIL:` line for it. gotestsum's standard-verbose format prints the `=== RUN` and
# `--- FAIL` lines read below, so the run takes no -v of its own (.github/scripts/go-test.sh's
# header says why).
named_tests() {
	local copy="$1" log="$2" tests="$3" package="$4" timeout="$5" test verdict=0
	(
		cd "$copy/packages/envoy" || exit 2
		export GOWORK=off
		named_go_test "$package" "^($(paste -sd '|' <<<"$tests"))\$" "$(events_jsonfile "$(basename "$copy")")" "$timeout"
	) >"$log" 2>&1
	MISSED=""
	TIMED_OUT=""
	if alarm_fired "$log"; then
		TIMED_OUT="$timeout"
	fi
	while read -r test; do
		if ! grep -q "^=== RUN   $test\$" "$log"; then
			MISSED="$MISSED $test (did not run)"
			verdict=2
		elif ! grep -q "^--- FAIL: $test " "$log" && ! timed_out "$log" "$test"; then
			MISSED="$MISSED $test (passed)"
			[ "$verdict" = 2 ] || verdict=1
		fi
	done <<<"$tests"
	return "$verdict"
}

# mutant_timeout is the -timeout a mutant's run of <tests> takes, in whole seconds, read off the
# baseline log <log> of the same tests: their time there, TIMEOUT_MULTIPLE times over, plus
# WAIT_MARGIN for the waits of internal/testwait, and never below TIMEOUT_FLOOR. It sums the
# `--- PASS: <Test> (<N>s)` line of every named test rather than taking the slowest alone,
# because one -timeout bounds the whole binary, which runs them all, and the proxy package runs
# its suite once per client, so a test has one such line per run.
mutant_timeout() { # <baseline log> <tests>
	awk -v tests="$2" -v margin="$WAIT_MARGIN" -v multiple="$TIMEOUT_MULTIPLE" -v floor="$TIMEOUT_FLOOR" '
		BEGIN { count = split(tests, named, "\n"); for (i = 1; i <= count; i++) want[named[i]] = 1 }
		/^--- PASS: / && ($3 in want) { seconds = $4; gsub(/[()s]/, "", seconds); total += seconds }
		END {
			bound = margin + multiple * total
			if (bound < floor) bound = floor
			printf "%d\n", (bound > int(bound) ? int(bound) + 1 : bound)
		}
	' "$1"
}

# baseline_passes runs <tests> in <package> of the unpatched copy, made once for the whole run,
# and answers 0 when every one of them ran and passed there. A named test that fails without the
# mutant - a database that refuses connections, a test broken on the head - would count as a
# catch once the mutant is applied, so a mutant is counted only after its tests pass here. BROKEN
# is set to the ones that failed or did not run, and MUTANT_TIMEOUT to the bound the mutant's own
# run of them takes (mutant_timeout). This run is the one with no unmutated time to read, so it
# takes the floor: a head whose test waits costs a minute a mutant here, not go test's ten.
baseline_passes() {
	local tests="$1" package="$2" log="$3" test passes=0
	if [[ ! -d "$WORK_DIR/.unpatched" ]]; then
		copy_envoy "$WORK_DIR/.unpatched" false
	fi
	(
		cd "$WORK_DIR/.unpatched/packages/envoy" || exit 2
		export GOWORK=off
		named_go_test "$package" "^($(paste -sd '|' <<<"$tests"))\$" "$(events_jsonfile "$(basename "$log" .unpatched.log).baseline")" "${TIMEOUT_FLOOR}s"
	) >"$log" 2>&1
	MUTANT_TIMEOUT="$(mutant_timeout "$log" "$tests")s"
	BROKEN=""
	while read -r test; do
		if ! grep -q "^--- PASS: $test " "$log" || grep -q "^--- FAIL: $test " "$log"; then
			BROKEN="$BROKEN $test"
			passes=1
		fi
	done <<<"$tests"
	return "$passes"
}

failures=0
unrun=()
skipped=()
for name in "${mutants[@]}"; do
	# The copy of the mutant before this one, whose verdict is printed: each is about 126 MB, and
	# no iteration reads another's copy. The last one goes with WORK_DIR in the EXIT trap.
	[[ -z "${copy:-}" ]] || rm -rf -- "$copy"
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
	started=$SECONDS
	copy="$WORK_DIR/$name"
	log="$WORK_DIR/$name.log"
	if [[ "$name" == proxy-* || "$name" == policy-* || "$name" == requests-* ]]; then
		case "$name" in
		policy-*) package=./internal/cipher/policy/ ;;
		requests-*) package=./internal/cipher/requests/ ;;
		*) package=./internal/cipher/proxy/ ;;
		esac
		tests="$(must_fail "$(mutant_file "$name")")"
		if [ -z "$tests" ]; then
			echo "FAIL: $name — the patch names no test that must fail (a '# must fail: <Test>' line), so nothing it could catch would count"
			failures=$((failures + 1))
			continue
		fi
		if ! baseline_passes "$tests" "$package" "$WORK_DIR/$name.unpatched.log"; then
			echo "UNKNOWN: $name — its named tests fail without the mutant:$BROKEN; $(grep -m1 -E 'connect|Error|error' "$WORK_DIR/$name.unpatched.log" | cut -c1-160)"
			unrun+=("$name")
			continue
		fi
	fi
	case "$name" in
	lean-*) copy_envoy "$copy" true ;;
	*) copy_envoy "$copy" false ;;
	esac
	if ! apply_patch "$copy" "$(mutant_file "$name")" "$log"; then
		echo "FAIL: $name — the patch does not apply: $(head -n 3 "$log" | tr '\n' ' ')"
		failures=$((failures + 1))
		continue
	fi

	if [[ "$name" == proxy-* || "$name" == policy-* || "$name" == requests-* ]]; then
		set +e
		named_tests "$copy" "$log" "$tests" "$package" "$MUTANT_TIMEOUT"
		verdict=$?
		set -e
		case "$verdict" in
		0) echo "PASS: $name — caught by each test it names: $(tr '\n' ' ' <<<"$tests")${TIMED_OUT:+(its -timeout of $TIMED_OUT ended the run with a test it names still running) }($((SECONDS - started))s)" ;;
		1)
			echo "FAIL: $name — not caught by every test it names:$MISSED ($((SECONDS - started))s)"
			failures=$((failures + 1))
			;;
		*)
			echo "FAIL: $name — a test it names did not run:$MISSED;${TIMED_OUT:+ its -timeout of $TIMED_OUT ended the run before them;} $(tail -n 3 "$log" | tr '\n' ' ')"
			failures=$((failures + 1))
			;;
		esac
		continue
	fi

	if [[ "$name" == lean-* ]]; then
		lean_dir="$copy/packages/envoy/internal/cipher/proxyrules/lean"
		if ! (cd "$lean_dir" && lake build) >"$log" 2>&1; then
			failed_proofs "$lean_dir" "$log"
			reason="$(grep -m1 -E '^error: ' "$log" | cut -c1-120)"
			if [[ -n "$OUTSIDE" ]]; then
				echo "FAIL: $name — the mutant does not build outside the proofs, at$OUTSIDE: ${reason:-see the build log}"
				failures=$((failures + 1))
			elif [[ -z "$FAILED_THEOREMS" ]]; then
				echo "FAIL: $name — lake build failed and named no line of a proof: $(tail -n 3 "$log" | tr '\n' ' ')"
				failures=$((failures + 1))
			else
				echo "PASS: $name — caught by lake build, a proof no longer holds: $FAILED_THEOREMS (${reason#error: }) ($((SECONDS - started))s)"
			fi
			continue
		fi
		model="$copy/packages/envoy/internal/cipher/proxyrules/lean/.lake/build/bin/airlock-model"
	else
		model="$MODEL"
	fi
	# The comparison needs a model it can start. Off GitHub Actions a path that names no file
	# makes FuzzAirlock skip, which would read as agreement, and on GitHub Actions fail for want
	# of it (PREREQUISITE_MISSING); neither compares a case, so the mutant is not run.
	if [[ ! -f "$model" || ! -x "$model" ]]; then
		echo "UNKNOWN: $name — not run: no executable model at $model for the comparison to start"
		unrun+=("$name")
		continue
	fi

	set +e
	compare "$copy" "$model" "$log"
	verdict=$?
	set -e
	case "$verdict" in
	0) echo "PASS: $name — caught by the comparison fuzz test on seed $(failing_seed "$log") ($((SECONDS - started))s)" ;;
	1)
		echo "FAIL: $name — nothing caught it: the mutated code still agrees with the model ($((SECONDS - started))s)"
		failures=$((failures + 1))
		;;
	3)
		echo "UNKNOWN: $name — not run: the comparison failed for want of its model, before any case reached it: $(first_line "$PREREQUISITE_MISSING" "$log")"
		unrun+=("$name")
		;;
	4)
		if [[ "$name" == lean-* ]]; then
			echo "PASS: $name — caught by the comparison fuzz test on seed $(failing_seed "$log"), the mutated model failing there: $(model_failure "$log") ($((SECONDS - started))s)"
		else
			echo "UNKNOWN: $name — not compared: the comparison failed in this checkout's own model, not on a case the two sides disagree on: $(model_failure "$log")"
			unrun+=("$name")
		fi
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
	echo "UNKNOWN: ${#unrun[@]} mutant(s) not run, so neither caught nor missed: ${unrun[*]}; a requests-* mutant needs BROKER_TEST_DATABASE_URL to name a Postgres server that answers (or --skip-database-mutants to leave it out on purpose), a mutant whose named tests fail without it needs those tests fixed first, a go-* or lean-* mutant needs an executable model its comparison can start, and a go-* mutant needs that model to answer each case"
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
