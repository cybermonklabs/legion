#!/usr/bin/env bash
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
NATS_MUTANT_PACKAGES=(
	natsgrant
	natslayout
	natslayout/reviewed
	natslayout/verify
	natscensus
	natsproof
	listenerwire/native
	internal/cipher/natscallout
	internal/cipher/closer
	internal/cipher/ends
	internal/cipher/sessionlist
	internal/cipher/sessionpath
	internal/cipher/oauthstore
	internal/cipher/api
	internal/cipher/oauth
	internal/cipher/projectaccess
	internal/cipher/proxy
	internal/dispatch/access
	../../dispatch/internal/access
	internal/ciphertoken
	internal/visible
	internal/cipherclient
	natscred
	internal/bus
	internal/catchup
	internal/catchup/mailrules
	internal/catchup/stores
	internal/catchup/calls
	internal/catchup/chains
	internal/catchup/copies
	internal/catchup/duties
	internal/catchup/forms
	internal/catchup/lists
	internal/catchup/topics
	internal/roleservice
	scripts/testdata/revocation-probe
	internal/topology
	infra/core
	infra/gcp
	infra/barrierread
	infra/census
	infra/hubfile
	infra/topology
	infra/accountgate
	infra/provider
)
NATS_DIR="${TMPDIR:-/tmp}/airlock-mutants"
ORIGINAL="$NATS_DIR/original"
COPY="$NATS_DIR/copy"
CALLOUTD_MANIFEST='{"command":"calloutd","binaries":[{"flags":[],"path":".test-bin/calloutd"}]}'
CALLOUTD_ROOT=""

usage() {
	cat <<'EOF'
usage: airlock-mutants.sh [--skip-database-mutants] [--apply-only [--part=<i>/<n>]] [<name>...]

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
minutes above 30s (90s by default). A requests-*.patch and a nats-session-path-*.patch,
nats-session-list-*.patch, nats-cut-*.patch, nats-loss-*.patch, nats-daemon-projects-*.patch, nats-sets-*.patch or service-end-*.patch need the Postgres
BROKER_TEST_DATABASE_URL names; without one it is not run, reported UNKNOWN, and the run exits 3.
A test of Dispatch uses the Postgres DISPATCH_TEST_DATABASE_URL names, or that one where it names none.

A proxy-*.patch header can instead name the one run its defect is in: `# fails in: http/1.1`
or `# fails in: h2`. Say in the header why only that run is affected. Each named test must
still pass in both runs on the unpatched copy and must fail in the named run on the patched
copy. The script refuses any other value, more than one `# fails in:` line, or a `# fails in:`
line in a policy-*.patch or requests-*.patch. The PASS line says which runs caught the mutant.

A nats-*.patch in internal/topology/testdata/mutants plants a fault in the topology step.
A nats-*.patch or a service-end-*.patch lives in the testdata/mutants of natsgrant, natslayout, natslayout/reviewed,
natslayout/verify, natscensus, natsproof, listenerwire/native, internal/cipher/natscallout, internal/cipher/closer,
internal/cipher/ends, internal/cipher/sessionlist,
internal/cipher/sessionpath, internal/cipher/oauthstore, internal/cipher/api, internal/cipher/oauth,
internal/cipher/projectaccess, internal/cipher/proxy, internal/dispatch/access or ../../dispatch/internal/access, internal/ciphertoken, internal/cipherclient, natscred, internal/bus, internal/catchup, internal/catchup/calls, internal/catchup/chains, internal/catchup/copies, internal/catchup/duties, internal/catchup/forms, internal/catchup/lists, internal/catchup/mailrules, internal/catchup/stores, internal/catchup/topics, internal/kvpublish, internal/roleservice, scripts/testdata/revocation-probe, infra/core,
infra/gcp, infra/barrierread, infra/census, infra/hubfile, infra/accountgate or infra/provider.
Its header names each package whose tests must fail,
`# package: ./<dir>/` (a directory of packages/envoy, such as ./natsgrant/ or ./infra/core/),
each followed by its `# must fail: <Test>` lines; a test may be a subtest, Test<Name>/<row> or
Test<Name>/<group>/<row>, each level of letters, digits, _ and -. Every other line of the header
but its first, which may be `# <name>: <the defect>`, is refused, as is a header of another form,
and the run exits 2. A run with a nats-*.patch or a service-end-*.patch holds $TMPDIR/airlock-mutants.lock from before its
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
infra module; the tests of the packages under ./internal/catchup/ and of ./listenerwire/native/ are
built with the tag natslive beside testhooks, and the latter read this checkout's
packages/contracts; ./infra/core/'s tests get the calloutd built from their own tree, through cmdtest's
ENVOY_TEST_BINARIES manifest. ./infra/gcp/'s tests are built with the tag natslive, and those that
render the hub with Helm take the program that CLUSTERED_HUB_HELM names, else the pinned Helm, which
the script downloads; those that run the config reloader take the one that CLUSTERED_HUB_RELOADER
names, else the one that the script builds from this checkout's tools/pinned; without either program,
a mutant that names a test of it is UNKNOWN and the others run.
A nats-*.patch also lives in the testdata/mutants of internal/visible.

  --skip-database-mutants   choose not to run the requests-*, nats-session-path-*,
                            nats-session-list-*, nats-cut-*, nats-loss-*, nats-daemon-projects-*, nats-sets-* and service-end-* mutants
                            when BROKER_TEST_DATABASE_URL names no database: each is reported
                            SKIPPED and listed at the end, and they alone do not make the run
                            exit 3
  --apply-only              only check that each mutant applies to the unpatched tree, with GNU
                            patch --dry-run, and run no test, build or model: a mutant that does
                            not apply prints FAIL:, one that does prints APPLIES:. The header
                            checks still run; a requests-* or nats-session-path-* mutant needs no
                            database here, and the run needs no go, lake, timeout, diff or flock.
                            CI runs this as //packages/envoy/scripts:airlock_mutants_apply_test
  --part=<i>/<n>            with --apply-only, check only every n-th mutant from the i-th, in
                            byte order of the names (1 <= i <= n), and print `part <i> of <n>: <k>
                            of the <all> mutants`
  <name>                    a patch's file name, with or without the .patch suffix (for example
                            policy-block-not-in-digest or proxy-connect-carried); with no name,
                            every mutant of the four directories, every nats-*.patch and every service-end-*.patch

No patch is ever applied to this repository. It prints one PASS:, FAIL:, UNKNOWN: or SKIPPED:
line per mutant (APPLIES: or FAIL: with --apply-only) and a summary naming each mutant that was
not run. It exits 1 when a mutant was not caught, or with --apply-only did not apply,
else 3 when a mutant was not run or when no mutant ran at all, else 0. It exits
2 for an AIRLOCK_MUTANT_RUN_TIMEOUT or AIRLOCK_MUTANT_BASELINE_TIMEOUT it does not take, a
nats-*.patch or service-end-*.patch header it refuses, the lock above held by another process, or a missing tool (go,
both patch and git, timeout for the proxy, policy, requests and NATS mutants, diff and flock for
the NATS mutants, lake for the model mutants; with --apply-only, only GNU patch), a --part it
does not take, a --part whose sort of the mutant names fails or gives another number of names, or,
with no name given, two patches of one name in the directories it reads, naming both.
EOF
}

if [[ -n "${BROKER_TEST_DATABASE_URL:-}" ]]; then
	export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$BROKER_TEST_DATABASE_URL}"
fi

SKIP_DATABASE_MUTANTS=false
APPLY_ONLY=false
PART=""
PART_GIVEN=false
names=()
for arg in "$@"; do
	case "$arg" in
	-h | --help)
		usage
		exit 0
		;;
	--skip-database-mutants) SKIP_DATABASE_MUTANTS=true ;;
	--apply-only) APPLY_ONLY=true ;;
	--part=*)
		PART="${arg#--part=}"
		PART_GIVEN=true
		;;
	-*)
		echo "airlock-mutants: unexpected option $arg" >&2
		usage >&2
		exit 2
		;;
	*) names+=("$arg") ;;
	esac
done

if [[ "$PART_GIVEN" == true ]]; then
	if [[ "$APPLY_ONLY" != true ]] || [[ ! "$PART" =~ ^([1-9][0-9]{0,3})/([1-9][0-9]{0,3})$ ]] ||
		((BASH_REMATCH[1] > BASH_REMATCH[2])); then
		echo "airlock-mutants: --part=$PART needs --apply-only and the form <i>/<n> with 1 <= i <= n" >&2
		exit 2
	fi
	PART_INDEX=${BASH_REMATCH[1]}
	PART_COUNT=${BASH_REMATCH[2]}
fi

if [[ "$APPLY_ONLY" != true ]] && ! command -v go >/dev/null 2>&1; then
	echo "airlock-mutants: go is not on PATH" >&2
	exit 2
fi
if ! command -v patch >/dev/null 2>&1 && ! command -v git >/dev/null 2>&1; then
	echo "airlock-mutants: neither patch nor git is on PATH, so no mutant can be applied" >&2
	exit 2
fi
if [[ "$APPLY_ONLY" == true ]] && ! command -v patch >/dev/null 2>&1; then
	echo "airlock-mutants: --apply-only needs GNU patch, whose --dry-run names each file it checks" >&2
	exit 2
fi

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

apply_patch() {
	local copy="$1" patch_file="$2" log="$3"
	if command -v patch >/dev/null 2>&1; then
		patch -p1 -s --batch --forward --no-backup-if-mismatch -d "$copy" -i "$patch_file" >"$log" 2>&1
	else
		(cd "$copy" && git apply -p1 "$patch_file") >"$log" 2>&1
	fi
}

reverse_patch() {
	local copy="$1" patch_file="$2" log="$3"
	if command -v patch >/dev/null 2>&1; then
		patch -R -p1 -s --batch --no-backup-if-mismatch -d "$copy" -i "$patch_file" >"$log" 2>&1
	else
		(cd "$copy" && git apply -R -p1 "$patch_file") >"$log" 2>&1
	fi
}

check_patch() {
	patch -p1 --batch --forward --dry-run -d "$REPO_DIR" -i "$1" >"$2" 2>&1
}

checked_files() {
	local log="$1" line file from='^(.*) \((renamed|copied|read) from (.*)\)$'
	local -a named
	CHECKED=()
	while IFS= read -r line; do
		if [[ "$line" != "checking file "* ]]; then
			continue
		fi
		line="${line#checking file }"
		named=("$line")
		if [[ "$line" =~ $from ]]; then
			named=("${BASH_REMATCH[1]}" "${BASH_REMATCH[3]}")
		fi
		for file in "${named[@]}"; do
			while [[ "$file" == *//* ]]; do file="${file//\/\//\/}"; done
			while [[ "$file" == */./* ]]; do file="${file//\/.\//\/}"; done
			while [[ "$file" == ./* ]]; do file="${file#./}"; done
			CHECKED+=("$file")
		done
	done <"$log"
}

failed_hunks() {
	local line file="" text=""
	while IFS= read -r line; do
		if [[ "$line" == "checking file "* ]]; then
			file="$line"
			continue
		fi
		if [[ -n "$file" ]]; then
			text+="$file "
			file=""
		fi
		text+="$line "
	done <"$1"
	echo "$text"
}

locate_mutant() {
	local dir
	PATCH_FILE=""
	case "$1" in
	proxy-*) PATCH_FILE="$PROXY_MUTANT_DIR/$1.patch" ;;
	policy-*) PATCH_FILE="$POLICY_MUTANT_DIR/$1.patch" ;;
	requests-*) PATCH_FILE="$REQUESTS_MUTANT_DIR/$1.patch" ;;
	nats-* | service-end-*)
		for dir in "${NATS_MUTANT_PACKAGES[@]}"; do
			if [[ -f "$ENVOY_DIR/$dir/testdata/mutants/$1.patch" ]]; then
				PATCH_FILE+="${PATCH_FILE:+$'\n'}$ENVOY_DIR/$dir/testdata/mutants/$1.patch"
			fi
		done
		;;
	*) PATCH_FILE="$MUTANT_DIR/$1.patch" ;;
	esac
}

mutants=()
if [[ ${#names[@]} -gt 0 ]]; then
	for name in "${names[@]}"; do
		name="${name%.patch}"
		locate_mutant "$name"
		patch_file="$PATCH_FILE"
		if [[ -z "$patch_file" ]] || [[ "$patch_file" != *$'\n'* && ! -f "$patch_file" ]]; then
			echo "airlock-mutants: no mutant named $name in $MUTANT_DIR, $PROXY_MUTANT_DIR, $POLICY_MUTANT_DIR, $REQUESTS_MUTANT_DIR or the testdata/mutants of ${NATS_MUTANT_PACKAGES[*]}" >&2
			exit 2
		fi
		mutants+=("$name")
	done
else
	declare -A discovered=()
	twice=()
	for patch_file in "$MUTANT_DIR"/*.patch "$PROXY_MUTANT_DIR"/proxy-*.patch "$POLICY_MUTANT_DIR"/policy-*.patch "$REQUESTS_MUTANT_DIR"/requests-*.patch; do
		if [[ -e "$patch_file" ]]; then
			name="${patch_file##*/}"
			name="${name%.patch}"
			if [[ -n "${discovered[$name]:-}" ]]; then
				twice+=("$name: ${discovered[$name]} and $patch_file")
			else
				discovered[$name]="$patch_file"
				mutants+=("$name")
			fi
		fi
	done
	for dir in "${NATS_MUTANT_PACKAGES[@]}"; do
		for patch_file in "$ENVOY_DIR/$dir/testdata/mutants"/{nats,service-end}-*.patch; do
			if [[ -e "$patch_file" ]]; then
				name="${patch_file##*/}"
				name="${name%.patch}"
				if [[ -n "${discovered[$name]:-}" ]]; then
					twice+=("$name: ${discovered[$name]} and $patch_file")
				else
					discovered[$name]="$patch_file"
					mutants+=("$name")
				fi
			fi
		done
	done
	if [[ ${#twice[@]} -gt 0 ]]; then
		printf 'airlock-mutants: two patches have the name %s; a run reads only one patch of a name\n' "${twice[@]}" >&2
		exit 2
	fi
fi

if [[ "$PART_GIVEN" == true ]]; then
	ordered=()
	if [[ ${#mutants[@]} -gt 0 ]]; then
		if ! sorted=$(printf '%s\n' "${mutants[@]}" | LC_ALL=C sort); then
			echo "airlock-mutants: LC_ALL=C sort of the ${#mutants[@]} mutant names failed, so no part can be chosen" >&2
			exit 2
		fi
		mapfile -t ordered <<<"$sorted"
	fi
	if [[ ${#ordered[@]} -ne ${#mutants[@]} ]]; then
		echo "airlock-mutants: sorting the ${#mutants[@]} mutants for --part gave ${#ordered[@]}, so no part can be chosen" >&2
		exit 2
	fi
	part=()
	for index in "${!ordered[@]}"; do
		if ((index % PART_COUNT + 1 == PART_INDEX)); then
			part+=("${ordered[index]}")
		fi
	done
	echo "part $PART_INDEX of $PART_COUNT: ${#part[@]} of the ${#mutants[@]} mutants"
	mutants=("${part[@]+"${part[@]}"}")
fi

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
			if [[ ! "$value" =~ ^(\.|\.\./\.\./dispatch)/([A-Za-z0-9_-]+/)+$ ]]; then
				echo "airlock-mutants: $name: invalid header line '$line': a package is a directory of packages/envoy, written ./<dir>/" >&2
				return 1
			fi
			if [[ ! -d "$ENVOY_DIR/$value" ]]; then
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

leave_out_database_mutant() {
	case "$1" in
	requests-* | nats-session-path-* | nats-session-list-* | nats-cut-* | nats-loss-* | nats-daemon-projects-* | nats-sets-* | service-end-*) ;;
	*) return 1 ;;
	esac
	if [[ -n "${BROKER_TEST_DATABASE_URL:-}" ]]; then
		return 1
	fi
	if [[ "$SKIP_DATABASE_MUTANTS" == true ]]; then
		echo "SKIPPED: $1 — --skip-database-mutants: its tests need the Postgres BROKER_TEST_DATABASE_URL names, and it names none"
		skipped+=("$1")
	else
		echo "UNKNOWN: $1 — not run: its tests need the Postgres BROKER_TEST_DATABASE_URL names, and it names none, so they would skip"
		unrun+=("$1")
	fi
}

needs_lake=false
needs_model=false
needs_timeout=false
needs_trees=false
for name in "${mutants[@]}"; do
	case "$name" in
	lean-*) needs_lake=true ;;
	proxy-* | policy-* | requests-*) needs_timeout=true ;;
	nats-* | service-end-*)
		needs_timeout=true
		needs_trees=true
		locate_mutant "$name"
		patch_file="$PATCH_FILE"
		if [[ "$patch_file" == *$'\n'* ]]; then
			echo "airlock-mutants: two patches are named $name: $(tr '\n' ' ' <<<"$patch_file")" >&2
			exit 2
		fi
		nats_plan "$name" "$patch_file" >/dev/null || exit 2
		;;
	*) needs_model=true ;;
	esac
done
if [[ "$APPLY_ONLY" == true ]]; then
	needs_lake=false needs_model=false needs_timeout=false needs_trees=false
fi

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

copy_envoy() {
	local dest="$1" with_lake="$2" from="${3:-$ENVOY_DIR}"
	mkdir -p "$dest/packages" "$dest/bazel/go"
	cp "$REPO_DIR/bazel/go/nats_server_stamp.bzl" "$dest/bazel/go/"
	if [[ "$with_lake" == true ]]; then
		tar -C "$from" -cf - . | tar -C "$dest/packages" -xf - --one-top-level=envoy
	else
		tar -C "$from" -cf - --exclude=./internal/cipher/proxyrules/lean/.lake . |
			tar -C "$dest/packages" -xf - --one-top-level=envoy
	fi
	cp -a "$from/../../dispatch" "$dest/dispatch"
}

compare() {
	local copy="$1" model="$2" log="$3"
	if (cd "$copy/packages/envoy" && GOWORK=off AIRLOCK_MODEL="$model" \
		go test -count=1 -tags testhooks -run FuzzAirlock ./internal/cipher/proxyrules/) >"$log" 2>&1; then
		return 1
	fi
	if grep -q -- '--- FAIL: FuzzAirlock' "$log"; then
		return 0
	fi
	return 2
}

failing_seed() {
	local seed
	seed="$(sed -n 's|^ *--- FAIL: FuzzAirlock/\([^ ]*\).*|\1|p' "$1" | head -n 1)"
	echo "${seed:-none, but a fixed case before the corpus}"
}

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

must_fail() {
	sed -n 's|^# must fail: \(Test[A-Za-z0-9_]*\)[[:space:]]*$|\1|p' "$1"
}

build_tests() {
	local copy="$1" package="$2" bin="$3" log="$4"
	(cd "$copy/packages/envoy" && GOWORK=off go test -c -o "$bin" -tags testhooks "$package") >"$log" 2>&1 || return 1
	[[ -x "$bin" ]]
}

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
		if [[ $status -gt 1 ]]; then
			RESULT="no verdict"
			REASON=": the test binary ended with exit status $status after the test passed"
		fi
	elif grep -q -e "^[[:space:]]*--- SKIP: $test " "$log"; then
		RESULT=skipped
	elif grep -Fxq "=== RUN   $test" "$log"; then
		RESULT="no verdict"
		if grep -q '^panic: test timed out after' "$log" || [[ "$status" == 124 || "$status" == 137 ]]; then
			REASON=": its deadline or a kill ended it"
		else
			REASON=": the test binary ended before the test gave a verdict (exit status $status)"
		fi
	else
		RESULT="did not run"
	fi
}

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

package_slug() {
	local slug="${1#./}"
	slug="${slug%/}"
	echo "${slug//\//-}"
}

nats_build() {
	local root="$1" package="$2" bin="$3" log="$4" module="$1/packages/envoy" target="$2" tags=(-tags testhooks)
	mkdir -p "$(dirname "$bin")"
	: >"$log"
	if [[ "$package" == ./internal/catchup/* || "$package" == ./listenerwire/native/ ]]; then
		tags=(-tags natslive,testhooks)
	fi
	if [[ "$package" == ./listenerwire/native/ ]]; then
		ln -sfn "$REPO_DIR/packages/contracts" "$root/packages/contracts"
	fi
	if [[ "$package" == ./infra/core/ ]]; then
		mkdir -p "$root/.test-bin"
		(cd "$root/packages/envoy" && GOWORK=off go build -o "$root/.test-bin/calloutd" ./internal/testnats/cmd/calloutd) \
			>>"$log" 2>&1 </dev/null || return 1
	fi
	if [[ "$package" == ./internal/catchup/ ]]; then
		tags=(-tags testhooks,natslive)
	fi
	if [[ "$package" == ../../dispatch/internal/* ]]; then
		module="$root/dispatch/internal"
		target="./${package#../../dispatch/internal/}"
	fi
	if [[ "$package" == ./infra/* ]]; then
		module="$module/infra"
		target="./${package#./infra/}"
		tags=()
		if [[ "$package" == ./infra/gcp/ ]]; then
			tags=(-tags natslive)
			if [[ -z "${CLUSTERED_HUB_HELM:-}" ]] &&
				bash "$REPO_DIR/scripts/fetch-ci-tool.sh" helm "$NATS_DIR/helm" >>"$log" 2>&1 </dev/null; then
				export CLUSTERED_HUB_HELM="$NATS_DIR/helm"
			fi
			if [[ -z "${CLUSTERED_HUB_RELOADER:-}" ]] &&
				GOWORK=off go -C "$REPO_DIR/tools/pinned/nats-server-config-reloader" build -o "$NATS_DIR/nats-server-config-reloader" \
					github.com/nats-io/nack/cmd/nats-server-config-reloader >>"$log" 2>&1 </dev/null; then
				export CLUSTERED_HUB_RELOADER="$NATS_DIR/nats-server-config-reloader"
			fi
		fi
	fi
	(cd "$module" && GOWORK=off go test "${tags[@]}" -c $("$root/packages/envoy/scripts/nats-server-stamp.sh") -o "$bin" "$target") >>"$log" 2>&1 </dev/null || return 2
	if [[ ! -x "$bin" ]]; then
		return 2
	fi
}

declare -A BASE_RESULT=() BASE_NOTE=() BASE_SECONDS=() BASE_LOG=() BASE_BIN=() BASE_BUILD_NOTE=() BASE_BUILD_LOG=()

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

run_nats_mutant() {
	local name="$1" patch_file="$2" started="$3"
	local entries=() entry package test key bin log status base deadline detail line=""
	local missed="" missed_log="" missed_build_log="" holes="" unknown="" unknown_log="" caught=""
	local -A bins=()
	mapfile -t entries < <(nats_plan "$name" "$patch_file")
	for entry in "${entries[@]}"; do
		read -r package test <<<"$entry"
		nats_baseline "$package" "$test"
		key="$package $test"
		if [[ "${BASE_RESULT[$key]}" != passed ]]; then
			if [[ -z "${BASE_BIN[$package]}" ]]; then
				missed_build_log="${missed_build_log:-${BASE_LOG[$key]}}"
			fi
			missed+="${missed:+, }$package $test (${BASE_RESULT[$key]}${BASE_NOTE[$key]})"
			missed_log="${missed_log:-${BASE_LOG[$key]}}"
		fi
	done
	if [[ -n "$missed" ]]; then
		# A compiler error names none of the grep's words, and a module download's path can
		# ("go: downloading github.com/pkg/errors"), so where a package's test binary did not build,
		# the first such build's log gives its last lines instead.
		if [[ -n "$missed_build_log" ]]; then
			detail="$(tail -n 3 "$missed_build_log" | tr '\n' ' ' || true)"
		else
			detail="$(grep -m1 -E 'connect|Error|error|panic' "$missed_log" | cut -c1-160 || true)"
		fi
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
	if ! reverse_patch "$COPY" "$patch_file" "$WORK_DIR/$name.reverse.log"; then
		line="FAIL: $name — the patch does not reverse in the copy: $(head -n 3 "$WORK_DIR/$name.reverse.log" | tr '\n' ' ')"
	elif ! { diff -rq --no-dereference "$ORIGINAL/packages/envoy" "$COPY/packages/envoy" && diff -rq --no-dereference "$ORIGINAL/dispatch" "$COPY/dispatch"; } >"$WORK_DIR/$name.diff" 2>&1; then
		line="FAIL: $name — the copy is not the unpatched tree once the patch is reversed: $(head -n 3 "$WORK_DIR/$name.diff" | tr '\n' ' ')"
	fi
	echo "$line"
	case "$line" in
	FAIL:*) failures=$((failures + 1)) ;;
	UNKNOWN:*) unrun+=("$name") ;;
	esac
}

apply_only() {
	local name="$1" patch_file="$2" log="$WORK_DIR/$1.log" status=0 file outside="" twice="" seen=" "
	check_patch "$patch_file" "$log" || status=$?
	checked_files "$log"
	for file in "${CHECKED[@]+"${CHECKED[@]}"}"; do
		if [[ ("$file" != packages/envoy/* && "$file" != dispatch/*) ||
			("$name" != lean-* && "$file" == packages/envoy/internal/cipher/proxyrules/lean/.lake/*) ]]; then
			outside+="$file "
		fi
		if [[ "$seen" == *" $file "* ]]; then
			twice+="$file "
		fi
		seen+="$file "
	done
	if [[ -n "$twice" ]]; then
		echo "FAIL: $name — the patch names ${twice% } twice, which a dry run cannot check: it reads each section against the unpatched file, and a full run against the file the earlier section changed"
	elif [[ "$status" != 0 ]]; then
		echo "FAIL: $name — the patch does not apply: $(failed_hunks "$log")"
	elif [[ ${#CHECKED[@]} -eq 0 ]]; then
		echo "FAIL: $name — the dry run exited 0 but named no file it checked, so nothing shows the patch applies"
	elif [[ -n "$outside" ]]; then
		echo "FAIL: $name — the patch names ${outside% }, which a full run's copy does not hold: it copies packages/envoy, without the Lean build directory for a mutant not named lean-*"
	else
		echo "APPLIES: $name — applies to the unpatched tree; no test ran"
		return
	fi
	failures=$((failures + 1))
}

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
	locate_mutant "$name"
	patch_file="$PATCH_FILE"
	log="$WORK_DIR/$name.log"
	if [[ "$name" == nats-* || "$name" == service-end-* ]] && [[ "$APPLY_ONLY" != true ]]; then
		if ! leave_out_database_mutant "$name"; then
			run_nats_mutant "$name" "$patch_file" "$started"
		fi
		continue
	fi
	if [[ "$name" == proxy-* || "$name" == policy-* || "$name" == requests-* ]]; then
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
		if [[ "$APPLY_ONLY" != true ]] && leave_out_database_mutant "$name"; then
			continue
		fi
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
		if [[ "$APPLY_ONLY" == true ]]; then
			apply_only "$name" "$patch_file"
			continue
		fi
		unpatched="$WORK_DIR/.unpatched"
		if [[ ! -d "$unpatched" ]]; then
			copy_envoy "$unpatched" false
		fi
		package_name="${package%/}"
		unpatched_bin="$unpatched/${package_name##*/}.test"
		unpatched_build_log="$unpatched_bin.build.log"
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
	if [[ "$APPLY_ONLY" == true ]]; then
		apply_only "$name" "$patch_file"
		continue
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
if [[ "$APPLY_ONLY" == true && $failures -gt 0 ]]; then
	echo "$failures of ${#mutants[@]} mutants failed --apply-only, each on a FAIL: line above; no test ran"
elif [[ "$APPLY_ONLY" == true ]]; then
	echo "$ran mutants, each applies to the unpatched tree; --apply-only ran no test, so none was caught or missed"
elif [[ $failures -gt 0 ]]; then
	echo "$failures of ${#mutants[@]} mutants were not caught"
else
	echo "$ran mutants, each caught"
fi
if [[ ${#skipped[@]} -gt 0 ]]; then
	echo "skipped by --skip-database-mutants, so neither caught nor missed: ${skipped[*]}"
fi
if [[ ${#unrun[@]} -gt 0 ]]; then
	echo "UNKNOWN: ${#unrun[@]} mutant(s) not run, so neither caught nor missed: ${unrun[*]}; a requests-*, nats-session-path-*, nats-session-list-*, nats-cut-*, nats-loss-*, nats-daemon-projects-*, nats-sets-* or service-end-* mutant needs BROKER_TEST_DATABASE_URL to name a Postgres server that answers (or --skip-database-mutants to leave it out on purpose), a mutant whose named tests fail without it needs those tests fixed first, and a nats-* or service-end-* mutant whose patched copy did not build or gave no verdict needs that build fixed or a longer AIRLOCK_MUTANT_RUN_TIMEOUT"
fi
if [[ $ran -eq 0 ]]; then
	echo "UNKNOWN: no mutant ran, so the run caught nothing"
fi

patched_under="every patch was applied under $WORK_DIR, never in $REPO_DIR"
if [[ "$needs_trees" == true ]]; then
	patched_under="every patch was applied under $WORK_DIR or $COPY, never in $REPO_DIR"
fi
if [[ "$APPLY_ONLY" == true ]]; then
	patched_under="--apply-only checked each patch against $REPO_DIR with a dry run, which applies nothing"
fi
if command -v jj >/dev/null 2>&1 && jj -R "$REPO_DIR" root >/dev/null 2>&1; then
	echo "The repository itself was never patched; jj -R $REPO_DIR status --no-pager:"
	jj -R "$REPO_DIR" status --no-pager || true
elif git -C "$REPO_DIR" rev-parse --git-dir >/dev/null 2>&1; then
	echo "The repository itself was never patched; git -C $REPO_DIR status --short:"
	git -C "$REPO_DIR" status --short || true
else
	echo "The repository itself was never patched: $patched_under."
fi

if [[ $failures -gt 0 ]]; then
	exit 1
fi
if [[ ${#unrun[@]} -gt 0 || $ran -eq 0 ]]; then
	exit 3
fi
