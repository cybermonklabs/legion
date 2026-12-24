#!/usr/bin/env bash
# compile-check.sh <proof-inputs dir> <tree root> <class> [<control id>...]
#
# Compiles each selected control's forcing overlay in one tree and runs no test. For each control of
# <proof-inputs dir>/controls.json it runs the control's own entry from that directory, in the
# control's working_directory of <tree root>, with the control's args, except that the TestName
# argument becomes TestCompileCheckOnly, a name no test has. The entry applies the forcing and
# builds the test binary with the overlay as a real run does; go test then finds no test to run.
#
# <class> head selects every control; any other value selects the controls whose base_class it is
# (main or a base class name). Control ids narrow the selection. A class no control has, an unknown
# id, or an id whose base_class is not <class> (head takes any) is refused with exit 2 before any
# control runs.
#
# A control passes only when forced-run.sh ends with exit 2 for "go test ran no test (no tests to
# run)", the reason it gives only when the output has no "[build failed]" or "[setup failed]" line,
# no "panic: " or "fatal error: " line, and go test's "testing: warning: no tests to run".
# --inverted prefixes that reason with "inverted: ", and --require wraps it or appends to it. Any
# other end fails the control with the entry's last verdict line quoted; a build failure adds the
# compiler's first lines from forced-run.sh's output file.
#
# Stdout: "COMPILE-CHECK <id> ok" or "COMPILE-CHECK <id> FAIL <reason>" per control, then
# "COMPILE-CHECK-TOTAL <class> checked <n> ok <k> FAIL <m>". Stderr: each entry's output, each line
# prefixed "compile-check: <id>: ". Exit 0 only when every control passes, else 1.
#
# As in the series scripts, an argument ending in .forcing.json or .patch that names a file beside
# controls.json, and a bare word that names a directory there, becomes that absolute path; options,
# ".", ".." and other paths stay as they are.
set -u

substitute=TestCompileCheckOnly

die() {
	printf 'compile-check: exit 2: %s\n' "$*" >&2
	exit 2
}

[ $# -ge 3 ] || die 'usage: compile-check.sh <proof-inputs dir> <tree root> <class> [<control id>...]'
command -v jq >/dev/null 2>&1 || die 'jq is not on PATH'
P=$(cd -P -- "$1" 2>/dev/null && pwd -P) || die "no proof-inputs directory $1"
R=$(cd -P -- "$2" 2>/dev/null && pwd -P) || die "no tree root $2"
class=$3
shift 3
controls="$P/controls.json"
[ -f "$controls" ] || die "no controls.json in $P"

if [ "$class" != head ]; then
	jq -e --arg class "$class" 'any(.[]; .base_class == $class)' "$controls" >/dev/null ||
		die "no control has base_class $class"
fi
if [ $# -eq 0 ]; then
	mapfile -t ids < <(jq -r --arg class "$class" '.[] | select($class == "head" or .base_class == $class) | .id' "$controls")
	[ "${#ids[@]}" -gt 0 ] || die "$controls selects no control for $class"
else
	for id in "$@"; do
		base=$(jq -r --arg id "$id" '[.[] | select(.id == $id)] | if length == 1 then .[0].base_class else empty end' "$controls")
		[ -n "$base" ] || die "unknown control id $id"
		[ "$class" = head ] || [ "$base" = "$class" ] || die "$id has base_class $base, not $class"
	done
	ids=("$@")
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/compile-check.XXXXXX") || die 'mktemp failed'
printf 'compile-check: evidence directory: %s\n' "$work" >&2

no_tests='(inverted: )?go test ran no test \(no tests to run\)'
ok_reason="^(${no_tests}(; the required log text is in the output)?|the required log text \".*\" is not in the output \(without --require: exit 2: ${no_tests}\))\$"

# check runs the control $id, given $entry, $wd and its args in a, in $cwork. It returns 0 when the
# control passes, and otherwise sets reason.
check() {
	local n=${#a[@]} name_at ctl_at source copy log rc line out stripped compiler i
	# Each entry takes a fixed number of positional arguments after its options. forced-run.sh's are
	# <module> <package> <TestName> <text> <forcing.json>; goroot-replay.sh's are <control dir>
	# <module> <package> <TestName> <text>; late-verdict-replay.sh passes its arguments after
	# <patch>, which end <module> <package> <TestName> <text>, to forced-run.sh before its own map.
	case $entry in
	forced-run.sh) name_at=$((n - 3)) ;;
	late-verdict-replay.sh | goroot-replay.sh) name_at=$((n - 2)) ;;
	*) reason="unknown entry $entry"; return 1 ;;
	esac
	[ -f "$P/$entry" ] || { reason="no entry $P/$entry"; return 1; }
	[ -d "$R/$wd" ] || { reason="the tree has no working directory $wd"; return 1; }
	if [ "$name_at" -lt 0 ] || [[ ${a[name_at]} != Test* ]]; then
		reason="$entry takes its TestName from argument $((name_at + 1)) of $n, which is not a test name"
		return 1
	fi
	for i in "${!a[@]}"; do
		case ${a[i]} in
		*.forcing.json | *.patch) [ -f "$P/${a[i]}" ] && a[i]="$P/${a[i]}" ;;
		*/* | -* | . | ..) ;;
		*) [ -d "$P/${a[i]}" ] && a[i]="$P/${a[i]}" ;;
		esac
	done
	a[name_at]=$substitute
	if [ "$entry" = goroot-replay.sh ]; then
		# goroot-replay.sh refuses a TestName other than its control directory's dependency.json
		# "test", so it gets a copy of that directory whose "test" is the substitute.
		ctl_at=$((n - 5))
		[ "$ctl_at" -ge 0 ] || { reason="goroot-replay.sh has no control directory argument"; return 1; }
		source=$(cd -- "$R/$wd" && realpath -e -- "${a[ctl_at]}") ||
			{ reason="cannot resolve the control directory ${a[ctl_at]}"; return 1; }
		copy="$cwork/control"
		cp -R -- "$source" "$copy" &&
			jq --arg test "$substitute" '.test = $test' "$source/dependency.json" >"$copy/dependency.json" ||
			{ reason="cannot copy the control directory $source with its test set to $substitute"; return 1; }
		a[ctl_at]=$copy
	fi
	if [ "$entry" = late-verdict-replay.sh ]; then
		# late-verdict-replay.sh only looks nats.go up in the module cache; fill it as the series does.
		(cd -- "$R/$wd" && go mod download github.com/nats-io/nats.go) >"$cwork/download.log" 2>&1 ||
			printf 'go mod download github.com/nats-io/nats.go failed\n' >>"$cwork/download.log"
		awk -v prefix="compile-check: $id: " '{ print prefix $0 }' "$cwork/download.log" >&2
	fi

	log="$cwork/entry.log"
	(cd -- "$R/$wd" && bash "$P/$entry" "${a[@]}") >"$log" 2>&1
	rc=$?
	awk -v prefix="compile-check: $id: " '{ print prefix $0 }' "$log" >&2
	line=$(awk '
		/^(forced-run|late-verdict-replay|goroot-replay): exit [0-9]+: / { verdict = $0 }
		/^(forced-run|late-verdict-replay|goroot-replay): / { named = $0 }
		NF { last = $0 }
		END { print (verdict != "" ? verdict : named != "" ? named : last) }
	' "$log")
	out=$(awk 'sub(/^forced-run: output: /, "") { out = $0 } END { print out }' "$log")
	if [ "$rc" -eq 2 ] && [ -n "$out" ] && [[ $line == "forced-run: exit 2: "*" ($out)" ]]; then
		stripped=${line#forced-run: exit 2: }
		stripped=${stripped% ($out)}
		[[ $stripped =~ $ok_reason ]] && return 0
	fi
	reason="exit $rc: \"$line\""
	if [ -n "$out" ] && [ -f "$out" ] && grep -qE '\[(build|setup) failed\]' "$out"; then
		compiler=$(awk '
			NF && !/^# / && !/^FAIL/ && !/^ok / && !/^go: downloading / {
				printf "%s%s", (n++ ? " | " : ""), $0
				if (n == 3) exit
			}' "$out")
		reason+=" compiler: \"$compiler\""
	fi
	return 1
}

checked=0 passed=0 failed=0
for id in "${ids[@]}"; do
	control=$(jq -c --arg id "$id" '.[] | select(.id == $id)' "$controls")
	entry=$(jq -r '.entry' <<<"$control")
	wd=$(jq -r '.working_directory' <<<"$control")
	mapfile -d '' -t a < <(jq -j '.args[] | (. + "\u0000")' <<<"$control")
	checked=$((checked + 1))
	cwork="$work/$checked"
	mkdir -p -- "$cwork" || die "mkdir $cwork failed"
	printf 'compile-check: %s: %s in %s, evidence in %s\n' "$id" "$entry" "$wd" "$cwork" >&2
	reason=""
	if check; then
		passed=$((passed + 1))
		printf 'COMPILE-CHECK %s ok\n' "$id"
	else
		failed=$((failed + 1))
		printf 'COMPILE-CHECK %s FAIL %s\n' "$id" "$reason"
	fi
done
printf 'COMPILE-CHECK-TOTAL %s checked %d ok %d FAIL %d\n' "$class" "$checked" "$passed" "$failed"
[ "$failed" -eq 0 ] || exit 1
