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
# The comparison fuzz test runs under .github/scripts/go-test.sh, with its retry off: a run
# against a mutant is expected to fail, so a rerun would only run the failure again. Its trace is
# off too, since the copy it runs in is no checkout of this repository. The script needs go and
# jq (go-test.sh reads each run's events with jq, and this script reads each test binary
# run's with it), GNU patch or git (the patches are plain unified diffs, and `git apply -p1`
# applies them where patch is not installed), gotestsum for the go-* and lean-* mutants, whose
# comparison go-test.sh runs under it, coreutils timeout for the proxy, policy and requests
# mutants, and, for the model mutants, lake from the Lean toolchain this environment names
# (ELAN_HOME and PATH are taken as they are); a missing tool exits 2. The Go mutants need the
# built model, and the proxy, policy and requests mutants need none. One PASS:, FAIL:, UNKNOWN:
# or SKIPPED: line per mutant; the exit is 1 when any mutant was not caught, else 3 when any was
# not run (UNKNOWN), else 0.
#
# Each run keeps its test2json events in a file of its own in the events directory:
# airlock-mutants-<mutant>.compare.jsonl for the comparison fuzz test, which go-test.sh writes,
# and for a proxy, policy or requests mutant airlock-mutants-<mutant>.jsonl for its named tests'
# runs on the mutated copy and airlock-mutants-<mutant>.baseline.jsonl for their runs on the
# unpatched one, where a proxy run's protocol comes before .jsonl (.http-1.1 or .h2). Each named
# test's test binary run, with -test.v=test2json, appends to the file of its mutant, side and
# protocol the events `go tool test2json -t -p` turns its output into, and the script reads the
# text those events hold, which is what -test.v prints. The events directory is
# $RUNNER_TEMP/untraced-test-events where RUNNER_TEMP is set, as on a runner, so that the
# airlock-lean job's step "Upload the untraced test events" keeps them, and under WORK_DIR, which
# the EXIT trap removes, elsewhere. They stay out of $RUNNER_TEMP/go-test-events, whose upload
# holds each package that ran tests there to the record of what go-test.sh's tracer saw: every run
# is in a copy of the tree under $TMPDIR, no checkout of this repository, so the comparison runs
# with the trace off and each named test's binary under no tracer at all.
#
# The comparison fuzz test runs under a -timeout of a minute, COMPARE_TIMEOUT, so a hang of either
# side ends it there rather than at go test's default ten minutes. A run that bound ends with the
# comparison still running reads, as above, as a catch for a lean-* mutant and as UNKNOWN for a
# go-* one, since the hang may be this checkout's own model's.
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
# The comparison fuzz test's run against a mutant is expected to fail, so it takes no merge
# group's retry.
export GO_TEST_RETRY=off
# This script's go tests run in a copy, no checkout of this repository: go-test.sh's case for off.
export GO_TEST_TRACE=off
# The comparison fuzz test's bound: the run takes about a second in CI (the airlock-lean job's own
# comparison step takes 8 s, its compile included, which a -timeout does not count).
COMPARE_TIMEOUT=60s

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
tests fail there is not run, is reported UNKNOWN, and the run exits 3. By default a proxy-*.patch must fail
each of them in both runs of the proxy package's TestMain, the HTTP/1.1 one and the h2-only one,
and must pass each in both on the unpatched copy. Each named test runs in a test binary run of its
own in each run, under a deadline of its own: AIRLOCK_MUTANT_RUN_TIMEOUT, whole seconds or
minutes above 30s (90s by default). A requests-*.patch needs the Postgres
BROKER_TEST_DATABASE_URL names; without one it is not run, reported UNKNOWN, and the run exits 3.
So is a go-*.patch or lean-*.patch whose comparison has no executable model to start, or fails
for want of one (testprereq.Require's prerequisite line), and a go-*.patch whose comparison
fails in this checkout's own model (it does not start or answer a case, or the comparison's
-timeout of a minute ends the run) rather than on a case the two sides disagree on.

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
2 for an AIRLOCK_MUTANT_RUN_TIMEOUT it does not take or a missing tool (go, jq, both patch and
git, gotestsum for the go-* and lean-* mutants, timeout for the proxy, policy and requests
mutants, lake for the model mutants).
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
if ! command -v jq >/dev/null 2>&1; then
	echo "airlock-mutants: jq is not on PATH, and this script reads each test binary run's events with it, as .github/scripts/go-test.sh, which the comparison fuzz test runs under, reads that run's" >&2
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
needs_runner=false
needs_timeout=false
for name in "${mutants[@]}"; do
	case "$name" in
	lean-*)
		needs_lake=true
		needs_runner=true
		;;
	proxy-* | policy-* | requests-*) needs_timeout=true ;;
	*)
		needs_model=true
		needs_runner=true
		;;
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
if [[ "$needs_runner" == true ]] && ! command -v gotestsum >/dev/null 2>&1; then
	echo "airlock-mutants: gotestsum is not on PATH (.github/actions/install-gotestsum installs it), and the comparison fuzz test of the go-* and lean-* mutants runs under .github/scripts/go-test.sh" >&2
	exit 2
fi
if [[ "$needs_timeout" == true ]] && ! command -v timeout >/dev/null 2>&1; then
	echo "airlock-mutants: coreutils timeout is not on PATH, so no named test's run can be ended at its deadline" >&2
	exit 2
fi

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/airlock-mutants.XXXXXX")"
trap 'rm -rf "$WORK_DIR"' EXIT

# EVENTS_DIR holds each run's test2json events (the header says which file each run writes).
EVENTS_DIR="${RUNNER_TEMP:-$WORK_DIR}/untraced-test-events"
mkdir -p "$EVENTS_DIR"
# ENVOY_MODULE is packages/envoy's module path, the start of the import path test2json writes
# into each event of a test binary run.
ENVOY_MODULE="$(awk '$1 == "module" { print $2; exit }' "$ENVOY_DIR/go.mod")"

# events_jsonfile names the file a run keeps its test2json events in: GO_TEST_JSONFILE for
# .github/scripts/go-test.sh, or the file keep_events appends a test binary run's to. <run> says
# which mutant made the run and which of its runs it was, so no two mutants, sides or protocols
# of one run of this script share a file.
events_jsonfile() { # <run>
	echo "$EVENTS_DIR/airlock-mutants-$1.jsonl"
}

# keep_events <import path> <jsonfile>: a test binary's -test.v=test2json output on standard
# input, turned into test2json events by `go tool test2json -t -p <import path>` and appended to
# <jsonfile>, and printed on standard output as the text those events' output holds, which is
# what -test.v prints.
keep_events() {
	go tool test2json -t -p "$1" | tee -a "$2" | jq -j 'select(.Action == "output") | .Output'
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

# timed_out reports whether go test's alarm ended the run in <log> with <test>, or a subtest of
# it, still running: the test binary passed its -timeout, and the panic it dies in lists each
# test that was running then (testing, M.startAlarm). No `--- FAIL: <test>` line is printed for
# such a test, because the binary dies before its result line. The time beside a running test
# is a time.Duration rounded to the second, which reads `1m5s` past a minute.
timed_out() { # <log> <test>
	grep -qE -- "$ALARM_PANIC" "$1" &&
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

# must_fail lists the tests a proxy, policy or requests mutant's header names, one
# `# must fail: <Test>` line each.
must_fail() {
	sed -n 's|^# must fail: \(Test[A-Za-z0-9_]*\)[[:space:]]*$|\1|p' "$1"
}

# build_tests compiles one copy's test binary of <package>. One go test line per package, each
# with the package path written out: a reader of what this script runs (check-ci-filters.sh's
# reducer, which cannot reduce a package in a variable) reads the three packages a mutant's tests
# are in. The caller decides whether to cache it.
build_tests() {
	local copy="$1" package="$2" bin="$3" log="$4"
	(
		cd "$copy/packages/envoy" || exit 2
		export GOWORK=off
		case "$package" in
		./internal/cipher/proxy/)
			go test -c -o "$bin" ./internal/cipher/proxy/
			;;
		./internal/cipher/policy/)
			go test -c -o "$bin" ./internal/cipher/policy/
			;;
		./internal/cipher/requests/)
			go test -c -o "$bin" ./internal/cipher/requests/
			;;
		*)
			echo "airlock-mutants: no go test line for the package $package" >&2
			exit 2
			;;
		esac
	) >"$log" 2>&1 || return 1
	[[ -x "$bin" ]]
}

# run_named_test runs <test> alone in <bin>, from its package's own directory as go test runs a
# test binary, under the run's deadline and a kill a minute past it, with
# AIRLOCK_PROXY_TEST_PROTOCOL set to <protocol>, or unset for none. The binary runs with
# -test.v=test2json and its output goes through keep_events, which appends its events to
# <events> and writes <log> as -test.v would print it; pipefail keeps the binary's exit status
# through that pipe. It sets RESULT to what the test reported - failed, passed, skipped, no
# verdict (it began and gave none) or did not run - and REASON to words that say why, where there
# are any: for no verdict, whether go test's alarm or the guard's kill ended the run (the alarm's
# line in the log, or timeout's status 124 or 137), or the binary ended on its own, with its exit
# status. The exit code alone cannot tell a test that failed from a binary that timed out, crashed
# or never ran the test. A proxy run whose one banner does not name <protocol> did not run as
# asked, so a TestMain that ignores the variable cannot pass for a catch.
run_named_test() {
	local copy="$1" package="$2" bin="$3" log="$4" test="$5" protocol="$6" events="$7"
	local package_name="${package%/}" status=0
	(
		if [[ -n "$protocol" ]]; then
			export AIRLOCK_PROXY_TEST_PROTOCOL="$protocol"
		else
			unset AIRLOCK_PROXY_TEST_PROTOCOL
		fi
		cd "$copy/packages/envoy/${package#./}" &&
			timeout -k 10s "$KILL_TIMEOUT" "$bin" -test.v=test2json -test.run "^$test\$" -test.timeout "$RUN_TIMEOUT" </dev/null 2>&1 |
			keep_events "$ENVOY_MODULE/${package_name#./}" "$events"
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
		if grep -qE -- "$ALARM_PANIC" "$log" || [[ "$status" == 124 || "$status" == 137 ]]; then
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
# Each run's events go to the file events_jsonfile names for <events run> and the run's protocol.
# MISSED is set to each run that did not give <expected>, and MISSED_LOG to the log that says why:
# the first run that did not run or gave no verdict, else the first that missed.
check_named_tests() {
	local copy="$1" package="$2" tests="$3" bin="$4" logs="$5" expected="$6" events_run="$7"
	local test protocol log run verdict=0
	mkdir -p "$logs"
	MISSED=""
	MISSED_LOG=""
	while read -r test; do
		for protocol in "${RUNS[@]}"; do
			log="$logs/$test${protocol:+.${protocol//\//-}}.log"
			run_named_test "$copy" "$package" "$bin" "$log" "$test" "$protocol" \
				"$(events_jsonfile "$events_run${protocol:+.${protocol//\//-}}")"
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
	# The copy of the mutant before this one, whose verdict is printed: each is about 126 MB, and
	# no iteration reads another's copy. The last one goes with WORK_DIR in the EXIT trap.
	[[ -z "${copy:-}" ]] || rm -rf -- "$copy"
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
		if ! check_named_tests "$unpatched" "$package" "$tests" "$unpatched_bin" "$WORK_DIR/$name.unpatched-runs" passed "$name.baseline"; then
			echo "UNKNOWN: $name — its named tests fail without the mutant:$MISSED; $(grep -m1 -E 'connect|Error|error|panic' "$MISSED_LOG" | cut -c1-160)"
			unrun+=("$name")
			continue
		fi
		if [[ -n "$fails_in" ]]; then
			RUNS=("$fails_in")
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
		check_named_tests "$copy" "$package" "$tests" "$bin" "$copy/runs" failed "$name" || verdict=$?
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
