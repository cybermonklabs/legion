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

RUN_TIMEOUT="${AIRLOCK_MUTANT_RUN_TIMEOUT-90s}"
run_seconds=0
if [[ "$RUN_TIMEOUT" =~ ^0*([0-9]+)([sm])$ && ${#BASH_REMATCH[1]} -le 10 ]]; then
	run_seconds="${BASH_REMATCH[1]}"
	if [[ "${BASH_REMATCH[2]}" == m ]]; then
		run_seconds=$((run_seconds * 60))
	fi
fi
if [[ $run_seconds -le 30 || $run_seconds -gt 9223372036 ]]; then
	printf 'airlock-mutants: invalid AIRLOCK_MUTANT_RUN_TIMEOUT %q: use whole seconds (s) or minutes (m), greater than 30s and at most 9223372036s\n' "$RUN_TIMEOUT" >&2
	exit 2
fi
KILL_TIMEOUT="$((run_seconds + 60))s"

apply_patch() {
	local copy="$1" patch_file="$2" log="$3"
	if command -v patch >/dev/null 2>&1; then
		patch -p1 -s --batch --forward -d "$copy" -i "$patch_file" >"$log" 2>&1
	else
		(cd "$copy" && git apply -p1 "$patch_file") >"$log" 2>&1
	fi
}

mutant_file() {
	case "$1" in
	proxy-*) echo "$PROXY_MUTANT_DIR/$1.patch" ;;
	policy-*) echo "$POLICY_MUTANT_DIR/$1.patch" ;;
	requests-*) echo "$REQUESTS_MUTANT_DIR/$1.patch" ;;
	*) echo "$MUTANT_DIR/$1.patch" ;;
	esac
}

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

failures=0
unrun=()
skipped=()
for name in "${mutants[@]}"; do
	started=$SECONDS
	copy="$WORK_DIR/$name"
	patch_file="$(mutant_file "$name")"
	log="$WORK_DIR/$name.log"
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
	echo "UNKNOWN: ${#unrun[@]} mutant(s) not run, so neither caught nor missed: ${unrun[*]}; a requests-* mutant needs BROKER_TEST_DATABASE_URL to name a Postgres server that answers (or --skip-database-mutants to leave it out on purpose), and a mutant whose named tests fail without it needs those tests fixed first"
fi
if [[ $ran -eq 0 ]]; then
	echo "UNKNOWN: no mutant ran, so the run caught nothing"
fi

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
