#!/usr/bin/env bash
# packages/github/scripts/gateway-mutants.sh
#
# Proves that the gateway's tests catch a defect. Each file of gateway/rules/testdata/mutants and
# of gateway/testdata/mutants is one defect as a unified diff, whose header names, one
# `# must fail: <Test>` line each, the tests that must catch it. For each, this script copies
# packages/github to a fresh directory under $TMPDIR, beside links to the repository's other
# modules and a copy of its go.work, so the copy builds as the repository does; applies that one
# patch there with patch -p1; and runs each named test alone, as
# `go test -run '^<Test>$' ./gateway/...`, under a deadline of its own.
#
#   - PASS: every named test ran and failed in the patched copy.
#   - FAIL: a named test passed or skipped in the patched copy: a hole in the tests.
#   - UNKNOWN: the mutant was not judged. Every named test first runs on an unpatched copy and must
#     pass there; one that fails or skips there (a test broken on the head, or one that skips for
#     a missing setting) would read as a catch. So is a patch that names no
#     test, reaches outside packages/github, or does not apply, and a named test that did not run
#     (a misspelt name, a copy that does not build) or gave no verdict before its deadline.
#
# The patches are never applied to this repository: every one is applied inside its copy, and a
# patch naming a path outside packages/github, which the copy links rather than copies, is refused
# before it is applied.
#
# Usage: packages/github/scripts/gateway-mutants.sh [<name>...]
#        with no name, every mutant of both directories; a name is a patch's file name, with or
#        without .patch. GATEWAY_MUTANT_RUN_TIMEOUT is each named test's deadline (120s by
#        default).
# Needs go, coreutils timeout, and GNU patch or git (`git apply -p1` reads the same diffs). One
# PASS:, FAIL: or UNKNOWN: line per mutant; exits 1 when any mutant was not caught, else 3 when any
# was not judged or none was found, else 0; 2 for a usage error or a missing tool.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
GITHUB_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
REPO_DIR="$(cd "$GITHUB_DIR/../.." && pwd)"
MUTANT_DIRS=("$GITHUB_DIR/gateway/rules/testdata/mutants" "$GITHUB_DIR/gateway/testdata/mutants")

usage() {
	cat <<'EOF'
usage: gateway-mutants.sh [<name>...]

Applies each mutant of packages/github/gateway/rules/testdata/mutants and
packages/github/gateway/testdata/mutants to a copy of packages/github under $TMPDIR and runs each
test its `# must fail: <Test>` lines name, alone, after that test passed on an unpatched copy.
PASS: every named test failed. FAIL: a named test passed or skipped. UNKNOWN: not judged.

  <name>   a patch's file name, with or without .patch; with no name, every mutant

GATEWAY_MUTANT_RUN_TIMEOUT: each named test's deadline, whole seconds or minutes (120s default).
Exits 1 when a mutant was not caught, else 3 when one was not judged or none was found, else 0.
EOF
}

names=()
for arg in "$@"; do
	case "$arg" in
	-h | --help)
		usage
		exit 0
		;;
	-*)
		echo "gateway-mutants: unexpected option $arg" >&2
		usage >&2
		exit 2
		;;
	*) names+=("${arg%.patch}") ;;
	esac
done

for tool in go timeout; do
	if ! command -v "$tool" >/dev/null 2>&1; then
		echo "gateway-mutants: $tool is not on PATH" >&2
		exit 2
	fi
done
if ! command -v patch >/dev/null 2>&1 && ! command -v git >/dev/null 2>&1; then
	echo "gateway-mutants: neither patch nor git is on PATH, so no mutant can be applied" >&2
	exit 2
fi

RUN_TIMEOUT="${GATEWAY_MUTANT_RUN_TIMEOUT-120s}"
if [[ ! "$RUN_TIMEOUT" =~ ^([1-9][0-9]{0,5})([sm])$ ]]; then
	printf 'gateway-mutants: invalid GATEWAY_MUTANT_RUN_TIMEOUT %q: use whole seconds (s) or minutes (m)\n' "$RUN_TIMEOUT" >&2
	exit 2
fi
run_seconds="${BASH_REMATCH[1]}"
if [[ "${BASH_REMATCH[2]}" == m ]]; then
	run_seconds=$((run_seconds * 60))
fi
KILL_TIMEOUT="$((run_seconds + 60))s"

mutant_file() {
	local dir
	for dir in "${MUTANT_DIRS[@]}"; do
		if [[ -f "$dir/$1.patch" ]]; then
			echo "$dir/$1.patch"
			return 0
		fi
	done
	return 1
}

mutants=()
if [[ ${#names[@]} -gt 0 ]]; then
	for name in "${names[@]}"; do
		if ! mutant_file "$name" >/dev/null; then
			echo "gateway-mutants: no mutant named $name in ${MUTANT_DIRS[*]}" >&2
			exit 2
		fi
		mutants+=("$name")
	done
else
	for dir in "${MUTANT_DIRS[@]}"; do
		for patch_file in "$dir"/*.patch; do
			[[ -e "$patch_file" ]] && mutants+=("$(basename "$patch_file" .patch)")
		done
	done
fi
if [[ ${#mutants[@]} -eq 0 ]]; then
	echo "UNKNOWN: no mutant patch found under ${MUTANT_DIRS[*]}"
	exit 3
fi

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/gateway-mutants.XXXXXX")"
trap 'rm -rf "$WORK_DIR"' EXIT

# make_copy lays out <dest> as the repository: a copy of packages/github, links to every other
# entry of the root and of packages/, and a copy of go.work and go.work.sum, so the copy builds
# with the workspace's own versions. A patch may write only under packages/github.
make_copy() {
	local dest="$1" entry name
	mkdir -p "$dest/packages/github"
	for entry in "$REPO_DIR"/* "$REPO_DIR"/.[!.]*; do
		[[ -e "$entry" ]] || continue
		name="$(basename "$entry")"
		case "$name" in
		packages | go.work | go.work.sum | .git | .jj) ;;
		*) ln -s "$entry" "$dest/$name" ;;
		esac
	done
	for entry in "$REPO_DIR"/packages/*; do
		name="$(basename "$entry")"
		[[ "$name" == github ]] || ln -s "$entry" "$dest/packages/$name"
	done
	cp "$REPO_DIR/go.work" "$dest/go.work"
	if [[ -f "$REPO_DIR/go.work.sum" ]]; then
		cp "$REPO_DIR/go.work.sum" "$dest/go.work.sum"
	fi
	tar -C "$GITHUB_DIR" -cf - . | tar -C "$dest/packages/github" -xf -
}

apply_patch() {
	local copy="$1" patch_file="$2" log="$3"
	if command -v patch >/dev/null 2>&1; then
		patch -p1 -s --batch --forward -d "$copy" -i "$patch_file" >"$log" 2>&1
	else
		(cd "$copy" && git apply -p1 "$patch_file") >"$log" 2>&1
	fi
}

# headers prints the paths of a patch's file headers: each "--- " line that a "+++ " line follows,
# and that line, so a removed line of text that begins with "--" is no header.
headers() {
	awk 'prev ~ /^--- / && /^\+\+\+ / { print substr(prev, 5); print substr($0, 5) } { prev = $0 }' "$1"
}

# outside names the first path of the patch's file headers that is not a/ or b/ under
# packages/github (or /dev/null), or says the patch holds no file header at all.
outside() {
	local path found=0
	while read -r path; do
		found=1
		path="${path%%$'\t'*}"
		case "$path" in
		/dev/null) ;;
		a/packages/github/* | b/packages/github/*)
			if [[ "$path" == *..* ]]; then
				echo "$path"
				return
			fi
			;;
		*)
			echo "$path"
			return
			;;
		esac
	done < <(headers "$1")
	if [[ "$found" -eq 0 ]]; then
		echo "no file header"
	fi
}

# run_test runs one test alone in <copy> and sets VERDICT: pass, fail, skip, unfinished (it ran
# and gave no verdict before its deadline) or norun (it did not run: a misspelt name, or a copy
# that does not build). A test of the same name in two packages is held to every run of it.
run_test() {
	local copy="$1" test="$2" log="$3" passes fails skips
	(cd "$copy/packages/github" && env -u GOWORK timeout -k 10 "$KILL_TIMEOUT" go test -count=1 -v -timeout "$RUN_TIMEOUT" -run "^${test}\$" ./gateway/...) >"$log" 2>&1 || true
	passes="$(grep -c -- "^--- PASS: ${test} " "$log" || true)"
	fails="$(grep -c -- "^--- FAIL: ${test} " "$log" || true)"
	skips="$(grep -c -- "^--- SKIP: ${test} " "$log" || true)"
	if [[ "$fails" -gt 0 && "$passes" -eq 0 && "$skips" -eq 0 ]]; then
		VERDICT=fail
	elif [[ "$passes" -gt 0 && "$fails" -eq 0 && "$skips" -eq 0 ]]; then
		VERDICT=pass
	elif [[ "$skips" -gt 0 && "$fails" -eq 0 ]]; then
		VERDICT=skip
	elif grep -q -- "^=== RUN   ${test}\$" "$log"; then
		VERDICT=unfinished
	else
		VERDICT=norun
	fi
}

show_log() {
	sed -e 's/^/    /' "$1" | tail -n 15
}

base_copy="$WORK_DIR/base"
make_copy "$base_copy"
declare -A base_verdict=()
caught=0
missed=0
unjudged=0
summary=()

for name in "${mutants[@]}"; do
	patch_file="$(mutant_file "$name")"
	mapfile -t tests < <(sed -n 's/^# must fail: *\([A-Za-z0-9_]*\) *$/\1/p' "$patch_file")
	if [[ ${#tests[@]} -eq 0 ]]; then
		echo "UNKNOWN: $name: the patch names no test (# must fail: <Test>)"
		unjudged=$((unjudged + 1))
		summary+=("$name")
		continue
	fi
	if reach="$(outside "$patch_file")" && [[ -n "$reach" ]]; then
		echo "UNKNOWN: $name: the patch names $reach, outside packages/github"
		unjudged=$((unjudged + 1))
		summary+=("$name")
		continue
	fi

	unready=""
	for test in "${tests[@]}"; do
		if [[ -z "${base_verdict[$test]+set}" ]]; then
			run_test "$base_copy" "$test" "$WORK_DIR/base-$test.log"
			base_verdict[$test]="$VERDICT"
		fi
		if [[ "${base_verdict[$test]}" != pass ]]; then
			unready+=" $test (${base_verdict[$test]})"
		fi
	done
	if [[ -n "$unready" ]]; then
		echo "UNKNOWN: $name: its named tests do not pass without the mutant:$unready"
		for test in "${tests[@]}"; do
			[[ "${base_verdict[$test]}" == pass ]] || show_log "$WORK_DIR/base-$test.log"
		done
		unjudged=$((unjudged + 1))
		summary+=("$name")
		continue
	fi

	copy="$WORK_DIR/$name"
	make_copy "$copy"
	if ! apply_patch "$copy" "$patch_file" "$WORK_DIR/$name.apply.log"; then
		echo "UNKNOWN: $name: the patch does not apply"
		show_log "$WORK_DIR/$name.apply.log"
		unjudged=$((unjudged + 1))
		summary+=("$name")
		rm -rf "$copy"
		continue
	fi

	holes=""
	unrun=""
	for test in "${tests[@]}"; do
		run_test "$copy" "$test" "$WORK_DIR/$name-$test.log"
		case "$VERDICT" in
		fail) ;;
		pass | skip) holes+=" $test ($VERDICT)" ;;
		*) unrun+=" $test ($VERDICT)" ;;
		esac
	done
	if [[ -n "$holes" ]]; then
		echo "FAIL: $name: not caught:$holes"
		missed=$((missed + 1))
	elif [[ -n "$unrun" ]]; then
		echo "UNKNOWN: $name: no verdict from:$unrun"
		for test in "${tests[@]}"; do
			show_log "$WORK_DIR/$name-$test.log"
		done
		unjudged=$((unjudged + 1))
		summary+=("$name")
	else
		echo "PASS: $name: caught by ${tests[*]}"
		caught=$((caught + 1))
	fi
	rm -rf "$copy"
done

echo "gateway-mutants: $caught caught, $missed not caught, $unjudged not judged, of ${#mutants[@]}"
if [[ ${#summary[@]} -gt 0 ]]; then
	echo "gateway-mutants: not judged: ${summary[*]}"
fi
if [[ "$missed" -gt 0 ]]; then
	exit 1
fi
if [[ "$unjudged" -gt 0 ]]; then
	exit 3
fi
