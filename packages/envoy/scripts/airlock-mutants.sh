#!/usr/bin/env bash
# packages/envoy/scripts/airlock-mutants.sh
#
# Proves that the airlock's tests and the Lean proofs catch a defect, which is the whole claim
# behind a model that is only as good as the test tying it to the Go functions, and behind a
# proxy whose wire handling no model covers, and behind the NATS grants, layouts and verifier,
# which no model covers either. Each file of internal/cipher/proxyrules/testdata/mutants,
# of internal/cipher/proxy/testdata/mutants, of internal/cipher/policy/testdata/mutants and of
# internal/cipher/requests/testdata/mutants, and each nats-*.patch of the testdata/mutants of a
# package NATS_MUTANT_PACKAGES names, is one defect as a unified diff. For each, this script copies
# packages/envoy to a directory under $TMPDIR (a fresh one, or for a nats-* mutant the fixed one
# below), applies that one patch there with patch -p1, and requires the copy to fail:
#
#   - a Go mutant (go-*.patch) must fail the comparison fuzz test over the committed seed
#     corpus, run as `go test -run FuzzAirlock ./internal/cipher/proxyrules/` with AIRLOCK_MODEL
#     naming the model this checkout already built;
#   - a model mutant (lean-*.patch) must fail `lake build` in the copy, because a proof no
#     longer holds, or, when it still builds, fail that same comparison against the mutated
#     model. The line says which of the two caught it, and for the build, the theorems of
#     Airlock/Proofs.lean its errors are in. A build that fails in another file (the model or
#     the program around it) is a mutant that does not build, and fails the run rather than
#     counting as caught;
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
#   - a NATS mutant (nats-*.patch) names in its header each package whose tests must fail, one
#     `# package: ./<dir>/` line each (a directory of packages/envoy, such as ./natsgrant/ or
#     ./infra/core/), each followed by one `# must fail: <Test>` line per test of that package. A
#     test may be a subtest, Test<Name>/<row> or Test<Name>/<group>/<row>, each level only letters,
#     digits, _ and -, so -test.run takes its levels as written, each anchored; its verdict is the
#     `--- FAIL: <full name>` line at any indent. Every line of the header, the lines before the
#     unified diff, is one of those, but the first, which may be `# <name>: <the defect>`. A header
#     that names no package, a package that names no test, a name two patches share or a line of
#     another form is refused before anything runs, and the run exits 2. The mutant is caught only
#     when every named test fails.
#     Each named test first runs on the original, one unpatched copy of packages/envoy per run of
#     this script at the fixed path $TMPDIR/airlock-mutants/original, so Go's build cache, keyed by
#     a package's directory, serves its compiles from one run to the next. There each (package,
#     test) runs once per run, under AIRLOCK_MUTANT_BASELINE_TIMEOUT (30m by default), and a pass
#     prints `BASELINE: <package> <test> <seconds>`, the seconds the test's own verdict line gives.
#     A baseline that fails, skips or gives no verdict leaves the mutant UNKNOWN. The patched copy
#     is one more fixed path, $TMPDIR/airlock-mutants/copy, made again from the original for each
#     mutant with the same tar: the script applies the patch there, builds each named package,
#     runs each named test under a deadline of twice its baseline plus testwait's 30s, or
#     AIRLOCK_MUTANT_RUN_TIMEOUT where that is longer, and prints it as
#     `DEADLINE: <package> <test> <seconds>s`. It then reverses the patch with the tool that
#     applied it and requires the copy to equal the original again, else the mutant fails. A named
#     test that passes, skips or does not run on the patched copy is a hole; one that gives no
#     verdict, or a package or calloutd that does not build, leaves the mutant UNKNOWN, never
#     caught. A package under ./infra/ is built from the copy's infra module with GOWORK=off, whose
#     replace of the envoy module names the copy's own packages/envoy. Before ./infra/core/'s test
#     binary, whose live tests start calloutd, the script builds calloutd from that same tree into
#     <tree>/.test-bin/calloutd, outside the test's deadline, and gives each of its test runs
#     cmdtest's ENVOY_TEST_BINARIES manifest naming it, with TEST_SRCDIR at the tree, so no test
#     builds a command itself and none starts a calloutd built from another tree. Two runs would
#     share those two trees, and each one's exit removes them, so a run with a NATS mutant holds
#     $TMPDIR/airlock-mutants.lock from before its first build to its exit; while another process
#     holds it, the run exits 2 naming it, having built and removed nothing.
#
# A mutant nothing catches is a hole in the tests or in the proofs, and this script fails on
# it. The patches are never applied to this repository: every one is applied inside the copy,
# and the run ends with jj's or git's status of the repository to show it is untouched.
#
# Usage: packages/envoy/scripts/airlock-mutants.sh [--skip-database-mutants] [<name>...]
#        with no name, every mutant of the four testdata/mutants directories and every
#        nats-*.patch of a NATS_MUTANT_PACKAGES package's; a name is a patch's file name, with or
#        without the .patch suffix (for example go-carries-value).
#
# Needs go, GNU patch or git (the patches are plain unified diffs, and `git apply -p1` applies
# them where patch is not installed), coreutils timeout for the proxy, policy, requests and NATS
# mutants, diff and flock for the NATS mutants, and, for the model mutants, lake from the Lean
# toolchain this environment names (ELAN_HOME and PATH are taken as they are); a missing tool
# exits 2. The Go mutants need the built model, and the proxy, policy, requests and NATS mutants
# need none. One PASS:, FAIL:, UNKNOWN: or SKIPPED: line per mutant, beside the NATS mutants'
# BASELINE: and DEADLINE: lines; the exit is 1 when any mutant was not caught, else 3 when any was
# not run (UNKNOWN), else 0.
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
# The packages, each a directory of packages/envoy, whose testdata/mutants hold the nats-*.patch
# mutants. airlock-mutants-apply.test.sh holds this list without infra/routes, where only
# airlock-mutants.test.sh's fixture tree holds patches, and its Bazel data holds the all_files of
# each package that holds a patch or a file one changes.
NATS_MUTANT_PACKAGES=(
	natsgrant
	natslayout
	natslayout/reviewed
	natslayout/verify
	natscensus
	internal/cipher/natscallout
	internal/bus
	infra/core
	infra/gcp
	infra/barrierread
	infra/routes
)
# A NATS mutant's two trees sit at fixed paths, so every build of one package reads the same
# directory and Go's build cache serves it from one mutant, and one run, to the next.
NATS_DIR="${TMPDIR:-/tmp}/airlock-mutants"
ORIGINAL="$NATS_DIR/original"
COPY="$NATS_DIR/copy"
CALLOUTD_MANIFEST='{"command":"calloutd","binaries":[{"flags":[],"path":".test-bin/calloutd"}]}'
# The tree whose calloutd run_named_test gives the test it runs, or empty for none.
CALLOUTD_ROOT=""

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

A proxy-*.patch header can instead name the one run its defect is in: `# fails in: http/1.1`
or `# fails in: h2`. Say in the header why only that run is affected. Each named test must
still pass in both runs on the unpatched copy and must fail in the named run on the patched
copy. The script refuses any other value, more than one `# fails in:` line, or a `# fails in:`
line in a policy-*.patch or requests-*.patch. The PASS line says which runs caught the mutant.

A nats-*.patch lives in the testdata/mutants of natsgrant, natslayout, natslayout/reviewed,
natslayout/verify, natscensus, internal/cipher/natscallout, internal/bus, infra/core, infra/gcp,
infra/barrierread or infra/routes. Its header names each package whose tests must fail,
`# package: ./<dir>/` (a directory of packages/envoy, such as ./natsgrant/ or ./infra/core/),
each followed by its `# must fail: <Test>` lines; a test may be a subtest, Test<Name>/<row> or
Test<Name>/<group>/<row>, each level of letters, digits, _ and -. Every other line of the header
but its first, which may be `# <name>: <the defect>`, is refused, as is a header of another form,
and the run exits 2. A run with a nats-*.patch holds $TMPDIR/airlock-mutants.lock from before its
first build to its exit, and exits 2 naming it, having built nothing, while another process holds
it. Each named test runs once per run on an unpatched copy at $TMPDIR/airlock-mutants/original,
under AIRLOCK_MUTANT_BASELINE_TIMEOUT (whole seconds or minutes above 30s, 30m by default), and a
pass prints `BASELINE: <package> <test> <seconds>`; a baseline that does not pass leaves the
mutant UNKNOWN. The patched copy, at $TMPDIR/airlock-mutants/copy, runs each named test under
twice its baseline plus 30s, or AIRLOCK_MUTANT_RUN_TIMEOUT where that is longer, printed as
`DEADLINE: <package> <test> <seconds>s`, and the mutant is caught only when every named test
fails. A named test that passes, skips or does not run there is a hole; one with no verdict, or a
package or calloutd that does not build, leaves the mutant UNKNOWN. Once the patch is reversed,
the copy must equal the unpatched one again. A package under ./infra/ is built from the copy's
infra module; ./infra/core/'s tests get the calloutd built from their own tree, through cmdtest's
ENVOY_TEST_BINARIES manifest.

  --skip-database-mutants   choose not to run the requests-* mutants when
                            BROKER_TEST_DATABASE_URL names no database: each is reported
                            SKIPPED and listed at the end, and they alone do not make the run
                            exit 3
  <name>                    a patch's file name, with or without the .patch suffix (for example
                            go-carries-value or proxy-connect-carried); with no name, every
                            mutant of the four directories and every nats-*.patch

No patch is ever applied to this repository. It prints one PASS:, FAIL:, UNKNOWN: or SKIPPED:
line per mutant and a summary naming each mutant that was not run. It exits 1 when a mutant
was not caught, else 3 when a mutant was not run or when no mutant ran at all, else 0. It exits
2 for an AIRLOCK_MUTANT_RUN_TIMEOUT or AIRLOCK_MUTANT_BASELINE_TIMEOUT it does not take, a
nats-*.patch header it refuses, the lock above held by another process, or a missing tool (go,
both patch and git, timeout for the proxy, policy, requests and NATS mutants, diff and flock for
the NATS mutants, lake for the model mutants).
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

# duration_seconds prints the whole seconds of a deadline written in whole seconds (s) or minutes
# (m), and answers 1 for another form or for one that testwait cannot use: testwait gives up 30s
# before the test binary's deadline, so a deadline of 30s or less would make a wait give up as it
# begins. The upper bound is the largest whole number of seconds Go's time.Duration can hold.
duration_seconds() {
	local seconds=0
	if [[ "$1" =~ ^0*([0-9]+)([sm])$ && ${#BASH_REMATCH[1]} -le 10 ]]; then
		seconds="${BASH_REMATCH[1]}"
		if [[ "${BASH_REMATCH[2]}" == m ]]; then
			seconds=$((seconds * 60))
		fi
	fi
	if [[ $seconds -le 30 || $seconds -gt 9223372036 ]]; then
		return 1
	fi
	echo "$seconds"
}

# A row that gives up under the default run deadline fails 60s into its run. A NATS mutant's
# baseline has a deadline of its own, since its unpatched run is what sizes the patched one.
RUN_TIMEOUT="${AIRLOCK_MUTANT_RUN_TIMEOUT-90s}"
if ! run_seconds="$(duration_seconds "$RUN_TIMEOUT")"; then
	printf 'airlock-mutants: invalid AIRLOCK_MUTANT_RUN_TIMEOUT %q: use whole seconds (s) or minutes (m), greater than 30s and at most 9223372036s\n' "$RUN_TIMEOUT" >&2
	exit 2
fi
BASELINE_TIMEOUT="${AIRLOCK_MUTANT_BASELINE_TIMEOUT-30m}"
if ! baseline_seconds="$(duration_seconds "$BASELINE_TIMEOUT")"; then
	printf 'airlock-mutants: invalid AIRLOCK_MUTANT_BASELINE_TIMEOUT %q: use whole seconds (s) or minutes (m), greater than 30s and at most 9223372036s\n' "$BASELINE_TIMEOUT" >&2
	exit 2
fi

# apply_patch applies one mutant inside the copy, never in the repository. GNU patch is the
# tool the patches are written for; git apply reads the same unified diff, and is what this
# script uses where patch is not installed. patch keeps no .orig of a file the patch meets at an
# offset, since a NATS mutant's copy must equal the unpatched tree once the patch is reversed.
apply_patch() {
	local copy="$1" patch_file="$2" log="$3"
	if command -v patch >/dev/null 2>&1; then
		patch -p1 -s --batch --forward --no-backup-if-mismatch -d "$copy" -i "$patch_file" >"$log" 2>&1
	else
		(cd "$copy" && git apply -p1 "$patch_file") >"$log" 2>&1
	fi
}

# reverse_patch takes one mutant back out of the copy, with the tool apply_patch chose.
reverse_patch() {
	local copy="$1" patch_file="$2" log="$3"
	if command -v patch >/dev/null 2>&1; then
		patch -R -p1 -s --batch --no-backup-if-mismatch -d "$copy" -i "$patch_file" >"$log" 2>&1
	else
		(cd "$copy" && git apply -R -p1 "$patch_file") >"$log" 2>&1
	fi
}

# nats_mutant_files prints each <name>.patch of a NATS_MUTANT_PACKAGES package's testdata/mutants,
# one per line.
nats_mutant_files() {
	local dir
	for dir in "${NATS_MUTANT_PACKAGES[@]}"; do
		if [[ -f "$ENVOY_DIR/$dir/testdata/mutants/$1.patch" ]]; then
			echo "$ENVOY_DIR/$dir/testdata/mutants/$1.patch"
		fi
	done
}

# mutant_file is the patch a mutant's name names: a proxy-*, policy-* or requests-* mutant's under
# that package's own testdata, a nats-* mutant's under the testdata of the NATS_MUTANT_PACKAGES
# package that holds it, every other under the airlock's.
mutant_file() {
	case "$1" in
	proxy-*) echo "$PROXY_MUTANT_DIR/$1.patch" ;;
	policy-*) echo "$POLICY_MUTANT_DIR/$1.patch" ;;
	requests-*) echo "$REQUESTS_MUTANT_DIR/$1.patch" ;;
	nats-*) nats_mutant_files "$1" ;;
	*) echo "$MUTANT_DIR/$1.patch" ;;
	esac
}

# The mutants to run: the names given, else every patch of the four testdata/mutants and every
# nats-*.patch, in name order within each directory.
mutants=()
if [[ ${#names[@]} -gt 0 ]]; then
	for name in "${names[@]}"; do
		name="${name%.patch}"
		patch_file="$(mutant_file "$name")"
		if [[ -z "$patch_file" ]] || [[ "$patch_file" != *$'\n'* && ! -f "$patch_file" ]]; then
			echo "airlock-mutants: no mutant named $name in $MUTANT_DIR, $PROXY_MUTANT_DIR, $POLICY_MUTANT_DIR, $REQUESTS_MUTANT_DIR or the testdata/mutants of ${NATS_MUTANT_PACKAGES[*]}" >&2
			exit 2
		fi
		mutants+=("$name")
	done
else
	for patch_file in "$MUTANT_DIR"/*.patch "$PROXY_MUTANT_DIR"/proxy-*.patch "$POLICY_MUTANT_DIR"/policy-*.patch "$REQUESTS_MUTANT_DIR"/requests-*.patch; do
		mutants+=("$(basename "$patch_file" .patch)")
	done
	for dir in "${NATS_MUTANT_PACKAGES[@]}"; do
		for patch_file in "$ENVOY_DIR/$dir/testdata/mutants"/nats-*.patch; do
			if [[ -e "$patch_file" ]]; then
				mutants+=("$(basename "$patch_file" .patch)")
			fi
		done
	done
fi

# nats_plan prints each (package, test) the header of <name>'s patch <file> names, one
# "<package> <test>" line each in the header's order, or says on stderr what is wrong with the
# header and answers 1. Only the lines before the unified diff are the header.
nats_plan() {
	local name="$1" patch_file="$2" line value package="" packages=" " tests=0 number=0
	while IFS= read -r line; do
		number=$((number + 1))
		case "$line" in
		'--- '*) break ;;
		'# package:'*)
			if [[ -n "$package" && $tests -eq 0 ]]; then
				echo "airlock-mutants: $name: the patch header's '# package: $package' names no test (a '# must fail: <Test>' line after it)" >&2
				return 1
			fi
			value="${line#\# package: }"
			value="${value%"${value##*[![:space:]]}"}"
			if [[ ! "$value" =~ ^\./([A-Za-z0-9_-]+/)+$ ]]; then
				echo "airlock-mutants: $name: invalid header line '$line': a package is a directory of packages/envoy, written ./<dir>/" >&2
				return 1
			fi
			if [[ ! -d "$ENVOY_DIR/${value#./}" ]]; then
				echo "airlock-mutants: $name: the patch header's '# package: $value' names no directory of $ENVOY_DIR" >&2
				return 1
			fi
			if [[ "$packages" == *" $value "* ]]; then
				echo "airlock-mutants: $name: the patch header names '# package: $value' twice" >&2
				return 1
			fi
			packages+="$value "
			package="$value"
			tests=0
			;;
		'# must fail:'*)
			value="${line#\# must fail: }"
			value="${value%"${value##*[![:space:]]}"}"
			if [[ -z "$package" ]]; then
				echo "airlock-mutants: $name: the patch header names no package before '$line' (a '# package: <dir>' line, such as '# package: ./natsgrant/')" >&2
				return 1
			fi
			if [[ ! "$value" =~ ^Test[A-Za-z0-9_]*(/[A-Za-z0-9_-]+)*$ ]]; then
				echo "airlock-mutants: $name: invalid header line '$line': a test is Test<Name>, or a subtest Test<Name>/<row> of more levels, each of letters, digits, _ and -" >&2
				return 1
			fi
			echo "$package $value"
			tests=$((tests + 1))
			;;
		*)
			if [[ $number -ne 1 || "$line" != "# $name: "?* ]]; then
				echo "airlock-mutants: $name: invalid header line '$line': each line of a header is '# package: ./<dir>/' or '# must fail: <Test>', but its first, which may be '# $name: <the defect>'" >&2
				return 1
			fi
			;;
		esac
	done <"$patch_file"
	if [[ -z "$package" ]]; then
		echo "airlock-mutants: $name: the patch header names no package (a '# package: <dir>' line, such as '# package: ./natsgrant/')" >&2
		return 1
	fi
	if [[ $tests -eq 0 ]]; then
		echo "airlock-mutants: $name: the patch header's '# package: $package' names no test (a '# must fail: <Test>' line after it)" >&2
		return 1
	fi
}

# database_mutant_unrun answers whether <name> is a mutant whose tests need the Postgres
# BROKER_TEST_DATABASE_URL names, on a run where it names none.
database_mutant_unrun() {
	[[ "$1" == requests-* && -z "${BROKER_TEST_DATABASE_URL:-}" ]]
}

needs_lake=false
needs_model=false
needs_timeout=false
needs_trees=false
for name in "${mutants[@]}"; do
	case "$name" in
	lean-*) needs_lake=true ;;
	proxy-* | policy-* | requests-*) needs_timeout=true ;;
	nats-*)
		needs_timeout=true
		needs_trees=true
		patch_file="$(mutant_file "$name")"
		if [[ "$patch_file" == *$'\n'* ]]; then
			echo "airlock-mutants: two patches are named $name: $(tr '\n' ' ' <<<"$patch_file")" >&2
			exit 2
		fi
		nats_plan "$name" "$patch_file" >/dev/null || exit 2
		;;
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
if [[ "$needs_trees" == true ]] && ! command -v diff >/dev/null 2>&1; then
	echo "airlock-mutants: diff is not on PATH, so no NATS mutant's copy can be held to the unpatched tree" >&2
	exit 2
fi
if [[ "$needs_trees" == true ]] && ! command -v flock >/dev/null 2>&1; then
	echo "airlock-mutants: flock is not on PATH, so no NATS mutant's trees can be held against another run" >&2
	exit 2
fi
# Two runs would share the trees under NATS_DIR, and the EXIT trap below removes them, so the lock
# is taken before that trap is set: a run refused here leaves the other run's trees as they are.
if [[ "$needs_trees" == true ]]; then
	exec {nats_lock}>"$NATS_DIR.lock"
	if ! flock -n "$nats_lock"; then
		echo "airlock-mutants: another run holds $NATS_DIR.lock, the lock on the NATS mutants' trees under $NATS_DIR; this run built nothing and removed nothing" >&2
		exit 2
	fi
fi

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/airlock-mutants.XXXXXX")"
cleanup() {
	rm -rf -- "$WORK_DIR"
	if [[ "$needs_trees" == true ]]; then
		rm -rf -- "$NATS_DIR"
	fi
}
trap cleanup EXIT

# copy_envoy writes a copy of packages/envoy, or of the tree <from> names, into
# <dest>/packages/envoy, laid out as in the repository so the patches' own a/packages/envoy/...
# paths apply with patch -p1. A Go mutant takes no copy of the Lean build directory: it compares
# against the model this checkout already built, and .lake is the biggest thing in the tree.
copy_envoy() {
	local dest="$1" with_lake="$2" from="${3:-$ENVOY_DIR}"
	mkdir -p "$dest/packages"
	if [[ "$with_lake" == true ]]; then
		tar -C "$from" -cf - . | tar -C "$dest/packages" -xf - --one-top-level=envoy
	else
		tar -C "$from" -cf - --exclude=./internal/cipher/proxyrules/lean/.lake . |
			tar -C "$dest/packages" -xf - --one-top-level=envoy
	fi
}

# compare runs the comparison fuzz test over the seed corpus in <copy>, against <model>, and
# answers 0 when the two sides disagreed, 1 when they agreed, 2 when the test did not run.
compare() {
	local copy="$1" model="$2" log="$3"
	if (cd "$copy/packages/envoy" && GOWORK=off AIRLOCK_MODEL="$model" \
		go test -count=1 -run FuzzAirlock ./internal/cipher/proxyrules/) >"$log" 2>&1; then
		return 1
	fi
	# A non-zero exit is the mutant caught only when the comparison itself failed; a copy
	# that does not build or a model that does not answer is a broken run, not a catch.
	if grep -q -- '--- FAIL: FuzzAirlock' "$log"; then
		return 0
	fi
	return 2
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

# build_tests compiles one copy's test binary. The caller decides whether to cache it.
build_tests() {
	local copy="$1" package="$2" bin="$3" log="$4"
	(cd "$copy/packages/envoy" && GOWORK=off go test -c -o "$bin" "$package") >"$log" 2>&1 || return 1
	[[ -x "$bin" ]]
}

# run_named_test runs <test> alone in <bin>, from its package's own directory as go test runs a
# test binary, under a deadline of <seconds> (the run's, when not given) and a kill a minute past
# it, with AIRLOCK_PROXY_TEST_PROTOCOL set to <protocol>, or unset for none. A subtest runs by each
# level of its name, anchored. Where CALLOUTD_ROOT names a tree, the run gets cmdtest's
# ENVOY_TEST_BINARIES manifest of the calloutd built into it, with TEST_SRCDIR at that tree and no
# TEST_WORKSPACE, which testcheckout would otherwise read as a Bazel runfiles tree. It sets RESULT
# to what the test reported - failed, passed, skipped, no verdict (it began and gave none) or did
# not run - read off the verdict line of its full name at any indent, as go test indents a
# subtest's, and REASON to words that say why, where there are any: for no verdict, whether go
# test's alarm or the guard's kill ended the run (the alarm's line in the log, or timeout's status
# 124 or 137), or the binary ended on its own, with its exit status. The exit code alone cannot
# tell a test that failed from a binary that timed out, crashed or never ran the test. A proxy run
# whose one banner does not name <protocol> did not run as asked, so a TestMain that ignores the
# variable cannot pass for a catch. DURATION is the whole seconds, rounded up, that the verdict
# line of the top-level test gives, the time the binary's own deadline counts, or 0.
run_named_test() {
	local copy="$1" package="$2" bin="$3" log="$4" test="$5" protocol="$6" seconds="${7:-$run_seconds}"
	local status=0 line
	(
		if [[ -n "$protocol" ]]; then
			export AIRLOCK_PROXY_TEST_PROTOCOL="$protocol"
		else
			unset AIRLOCK_PROXY_TEST_PROTOCOL
		fi
		if [[ -n "$CALLOUTD_ROOT" ]]; then
			export ENVOY_TEST_BINARIES="$CALLOUTD_MANIFEST" TEST_SRCDIR="$CALLOUTD_ROOT"
			unset TEST_WORKSPACE
		fi
		cd "$copy/packages/envoy/${package#./}" &&
			timeout -k 10s "$((seconds + 60))s" "$bin" -test.v -test.run "^${test//\//\$/^}\$" -test.timeout "${seconds}s" </dev/null
	) >"$log" 2>&1 || status=$?
	DURATION=0
	line="$(grep -m1 -e "^--- [A-Z]*: ${test%%/*} (" "$log" || true)"
	if [[ "$line" =~ \(([0-9]+)(\.([0-9]+))?s\)$ ]]; then
		DURATION=$((10#${BASH_REMATCH[1]}))
		if [[ "${BASH_REMATCH[3]}" =~ [1-9] ]]; then
			DURATION=$((DURATION + 1))
		fi
	fi
	REASON=""
	if [[ -n "$protocol" ]] &&
		[[ "$(grep -a "^proxy: every rig's client speaks .* to a bound host in the run below$" "$log" || true)" != "proxy: every rig's client speaks $protocol to a bound host in the run below" ]]; then
		RESULT="did not run"
		REASON=": the binary did not run $protocol alone"
		return
	fi
	if grep -q -e "^[[:space:]]*--- FAIL: $test " "$log"; then
		RESULT=failed
	elif grep -q -e "^[[:space:]]*--- PASS: $test " "$log"; then
		RESULT=passed
	elif grep -q -e "^[[:space:]]*--- SKIP: $test " "$log"; then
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

# package_slug names a file of <package>: its directory, with dashes for its slashes.
package_slug() {
	local slug="${1#./}"
	slug="${slug%/}"
	echo "${slug//\//-}"
}

# nats_build builds <package>'s test binary <bin> from the tree under <root>, logging to <log>: a
# package under ./infra/ from the tree's infra module, whose replace of the envoy module names the
# tree's own packages/envoy, every other from packages/envoy, each with GOWORK=off so that no
# go.work binds another tree. For ./infra/core/ it first builds calloutd from that same tree into
# <root>/.test-bin, the binary run_named_test's manifest names. It answers 1 when calloutd did not
# build and 2 when the test binary did not.
nats_build() {
	local root="$1" package="$2" bin="$3" log="$4" module="$1/packages/envoy" target="$2"
	mkdir -p "$(dirname "$bin")"
	: >"$log"
	if [[ "$package" == ./infra/core/ ]]; then
		mkdir -p "$root/.test-bin"
		(cd "$root/packages/envoy" && GOWORK=off go build -o "$root/.test-bin/calloutd" ./internal/testnats/cmd/calloutd) \
			>>"$log" 2>&1 </dev/null || return 1
	fi
	if [[ "$package" == ./infra/* ]]; then
		module="$module/infra"
		target="./${package#./infra/}"
	fi
	(cd "$module" && GOWORK=off go test -c -o "$bin" "$target") >>"$log" 2>&1 </dev/null || return 2
	if [[ ! -x "$bin" ]]; then
		return 2
	fi
}

# The baselines of this run, by "<package> <test>": BASE_RESULT is run_named_test's RESULT,
# BASE_NOTE its REASON, BASE_SECONDS a pass's DURATION and BASE_LOG the log of one that did not
# pass. BASE_BIN is each package's test binary built from the original, empty where a build failed,
# BASE_BUILD_NOTE says which, and BASE_BUILD_LOG holds its output.
declare -A BASE_RESULT=() BASE_NOTE=() BASE_SECONDS=() BASE_LOG=() BASE_BIN=() BASE_BUILD_NOTE=() BASE_BUILD_LOG=()

# nats_baseline runs <test> of <package> on the original once per run of this script, under
# AIRLOCK_MUTANT_BASELINE_TIMEOUT, and prints a pass's BASELINE: line before its log is removed;
# every later mutant that names the same test reads the result it left.
nats_baseline() {
	local package="$1" test="$2" key="$1 $2" bin log status=0
	if [[ -n "${BASE_RESULT[$key]+set}" ]]; then
		return 0
	fi
	if [[ -z "${BASE_BIN[$package]+set}" ]]; then
		bin="$WORK_DIR/original-bins/$(package_slug "$package").test"
		BASE_BUILD_LOG[$package]="$bin.build.log"
		nats_build "$ORIGINAL" "$package" "$bin" "$bin.build.log" || status=$?
		BASE_BIN[$package]=""
		case "$status" in
		0) BASE_BIN[$package]="$bin" ;;
		1) BASE_BUILD_NOTE[$package]=": calloutd did not build in the unpatched tree" ;;
		*) BASE_BUILD_NOTE[$package]=": its test binary did not build in the unpatched tree" ;;
		esac
	fi
	if [[ -z "${BASE_BIN[$package]}" ]]; then
		BASE_RESULT[$key]="did not run"
		BASE_NOTE[$key]="${BASE_BUILD_NOTE[$package]}"
		BASE_LOG[$key]="${BASE_BUILD_LOG[$package]}"
		return 0
	fi
	mkdir -p "$WORK_DIR/baselines"
	log="$WORK_DIR/baselines/$(package_slug "$package").${test//\//-}.log"
	CALLOUTD_ROOT=""
	if [[ "$package" == ./infra/core/ ]]; then
		CALLOUTD_ROOT="$ORIGINAL"
	fi
	run_named_test "$ORIGINAL" "$package" "${BASE_BIN[$package]}" "$log" "$test" "" "$baseline_seconds"
	CALLOUTD_ROOT=""
	BASE_RESULT[$key]="$RESULT"
	BASE_NOTE[$key]="$REASON"
	if [[ "$RESULT" == passed ]]; then
		BASE_SECONDS[$key]="$DURATION"
		echo "BASELINE: $package $test $DURATION"
		rm -f -- "$log"
	else
		BASE_LOG[$key]="$log"
	fi
}

# run_nats_mutant runs the NATS mutant <name>, whose patch is <file>, begun at <started> seconds,
# and prints its line: first the baselines of the tests its header names, then those tests on the
# patched copy, made again from the original, each under the deadline its baseline sizes. Last it
# reverses the patch and holds the copy to the original.
run_nats_mutant() {
	local name="$1" patch_file="$2" started="$3"
	local entries=() entry package test key bin log status base deadline detail line=""
	local missed="" missed_log="" holes="" unknown="" unknown_log="" caught=""
	local -A bins=()
	mapfile -t entries < <(nats_plan "$name" "$patch_file")
	for entry in "${entries[@]}"; do
		read -r package test <<<"$entry"
		nats_baseline "$package" "$test"
		key="$package $test"
		if [[ "${BASE_RESULT[$key]}" != passed ]]; then
			missed+="${missed:+, }$package $test (${BASE_RESULT[$key]}${BASE_NOTE[$key]})"
			missed_log="${missed_log:-${BASE_LOG[$key]}}"
		fi
	done
	if [[ -n "$missed" ]]; then
		detail="$(grep -m1 -E 'connect|Error|error|panic' "$missed_log" | cut -c1-160 || true)"
		echo "UNKNOWN: $name — its named tests fail without the mutant: $missed${detail:+; $detail}"
		unrun+=("$name")
		return 0
	fi

	rm -rf -- "$COPY"
	copy_envoy "$COPY" false "$ORIGINAL/packages/envoy"
	log="$WORK_DIR/$name.log"
	if ! apply_patch "$COPY" "$patch_file" "$log"; then
		echo "FAIL: $name — the patch does not apply: $(head -n 3 "$log" | tr '\n' ' ')"
		failures=$((failures + 1))
		return 0
	fi
	for entry in "${entries[@]}"; do
		read -r package test <<<"$entry"
		key="$package $test"
		if [[ -z "${bins[$package]+set}" ]]; then
			bin="$WORK_DIR/copy-bins/$(package_slug "$package").test"
			status=0
			nats_build "$COPY" "$package" "$bin" "$bin.build.log" || status=$?
			if [[ $status == 1 ]]; then
				line="UNKNOWN: $name — calloutd did not build from the patched copy: $(tail -n 3 "$bin.build.log" | tr '\n' ' ')"
				break
			elif [[ $status != 0 ]]; then
				line="UNKNOWN: $name — the test binary of $package did not build from the patched copy: $(tail -n 3 "$bin.build.log" | tr '\n' ' ')"
				break
			fi
			bins[$package]="$bin"
		fi
		base="${BASE_SECONDS[$key]}"
		deadline=$((2 * base + 30))
		if [[ $deadline -lt $run_seconds ]]; then
			deadline=$run_seconds
		fi
		echo "DEADLINE: $package $test ${deadline}s"
		CALLOUTD_ROOT=""
		if [[ "$package" == ./infra/core/ ]]; then
			CALLOUTD_ROOT="$COPY"
		fi
		log="$WORK_DIR/$name.$(package_slug "$package").${test//\//-}.log"
		run_named_test "$COPY" "$package" "${bins[$package]}" "$log" "$test" "" "$deadline"
		CALLOUTD_ROOT=""
		case "$RESULT" in
		failed) caught+="${caught:+, }$package $test" ;;
		"no verdict")
			unknown+="${unknown:+, }$package $test ($RESULT$REASON)"
			unknown_log="${unknown_log:-$log}"
			;;
		*) holes+="${holes:+, }$package $test ($RESULT$REASON)" ;;
		esac
	done
	# Only the original's binaries are run again; each patched one is tens of MB.
	rm -rf -- "$WORK_DIR/copy-bins"
	if [[ -z "$line" ]]; then
		if [[ -n "$holes" ]]; then
			line="FAIL: $name — not caught by every test it names: $holes ($((SECONDS - started))s)"
		elif [[ -n "$unknown" ]]; then
			line="UNKNOWN: $name — a test it names gave no verdict: $unknown; $(tail -n 3 "$unknown_log" | tr '\n' ' ' | cut -c1-240) ($((SECONDS - started))s)"
		else
			line="PASS: $name — caught by each test it names: $caught ($((SECONDS - started))s)"
		fi
	fi
	# The next mutant gets a copy made again, so this holds the patch to be the only difference
	# between the two trees: a patch that does not reverse, or a build or test that wrote into the
	# tree, fails the mutant whatever its tests said.
	if ! reverse_patch "$COPY" "$patch_file" "$WORK_DIR/$name.reverse.log"; then
		line="FAIL: $name — the patch does not reverse in the copy: $(head -n 3 "$WORK_DIR/$name.reverse.log" | tr '\n' ' ')"
	elif ! diff -rq --no-dereference "$ORIGINAL/packages/envoy" "$COPY/packages/envoy" >"$WORK_DIR/$name.diff" 2>&1; then
		line="FAIL: $name — the copy is not the unpatched tree once the patch is reversed: $(head -n 3 "$WORK_DIR/$name.diff" | tr '\n' ' ')"
	fi
	echo "$line"
	case "$line" in
	FAIL:*) failures=$((failures + 1)) ;;
	UNKNOWN:*) unrun+=("$name") ;;
	esac
}

# The original is frozen once per run, before any mutant, so every baseline reads one tree.
if [[ "$needs_trees" == true ]]; then
	rm -rf -- "$ORIGINAL" "$COPY"
	copy_envoy "$ORIGINAL" false
fi

failures=0
unrun=()
skipped=()
for name in "${mutants[@]}"; do
	started=$SECONDS
	copy="$WORK_DIR/$name"
	patch_file="$(mutant_file "$name")"
	log="$WORK_DIR/$name.log"
	if [[ "$name" == nats-* ]]; then
		run_nats_mutant "$name" "$patch_file" "$started"
		continue
	fi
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
	echo "UNKNOWN: ${#unrun[@]} mutant(s) not run, so neither caught nor missed: ${unrun[*]}; a requests-* mutant needs BROKER_TEST_DATABASE_URL to name a Postgres server that answers (or --skip-database-mutants to leave it out on purpose), a mutant whose named tests fail without it needs those tests fixed first, and a nats-* mutant whose patched copy did not build or gave no verdict needs that build fixed or a longer AIRLOCK_MUTANT_RUN_TIMEOUT"
fi
# A run that left every mutant out, by --skip-database-mutants or for any other reason, caught
# nothing at all, which is no pass either.
if [[ $ran -eq 0 ]]; then
	echo "UNKNOWN: no mutant ran, so the run caught nothing"
fi

# Last, the assurance that this run changed nothing here: every patch was applied inside
# WORK_DIR, or a NATS mutant's inside COPY, both of which the EXIT trap removes, and never in the
# repository. jj's status where the checkout is a jj repository and git's where it is a git one,
# such as a git worktree; neither decides the exit, which is the mutants' alone.
patched_under="$WORK_DIR"
if [[ "$needs_trees" == true ]]; then
	patched_under="$WORK_DIR or $COPY"
fi
if command -v jj >/dev/null 2>&1 && jj -R "$REPO_DIR" root >/dev/null 2>&1; then
	echo "The repository itself was never patched; jj -R $REPO_DIR status --no-pager:"
	jj -R "$REPO_DIR" status --no-pager || true
elif git -C "$REPO_DIR" rev-parse --git-dir >/dev/null 2>&1; then
	echo "The repository itself was never patched; git -C $REPO_DIR status --short:"
	git -C "$REPO_DIR" status --short || true
else
	echo "The repository itself was never patched: every patch was applied under $patched_under, never in $REPO_DIR."
fi

if [[ $failures -gt 0 ]]; then
	exit 1
fi
if [[ ${#unrun[@]} -gt 0 || $ran -eq 0 ]]; then
	exit 3
fi
