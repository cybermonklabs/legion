#!/usr/bin/env bash
# forced-run.sh: one forced run of one Go test, and its verdict as the exit status.
#
#   forced-run.sh [--inverted] [--race [--test-file <basename.go>]] [--timeout <d>] [--wall <duration>] [--require '<log text>'] [--forbid '<text>'] <module dir> <package> <TestName> '<recorded assertion text>' <forcing.json>
#   forced-run.sh [--inverted] [--race --test-file <basename.go>] [--require '<log text>'] [--forbid '<text>'] --parse <output file> <TestName> '<recorded assertion text>'
#
# forcing.json maps a file path relative to the module to a patch file, whose path is relative to
# forcing.json's own directory: {"internal/kvwatch/shutdown.go": "end-hold.patch"}. For each entry
# the script copies this tree's own file into a `mktemp -d` directory under $TMPDIR, applies the
# patch to the copy (`patch --forward --batch --fuzz=0`), and writes Go's -overlay JSON keyed by the file's
# absolute path in this tree. A missing target is accepted only for a single-file unified addition
# from /dev/null, which is patched into a private empty copy, never into the source tree.
# Then, in the module, it runs
#
#   GOMAXPROCS=2 go test -count=1 -v [-timeout <d>] -overlay=<that JSON> -run '^<TestName>$' ./<package>/
#
# with stdout and stderr captured to a file whose path it prints on stderr. A subtest name (A/b)
# anchors each part (-run '^A$/^b$'); its own result line is indented, so it never decides a
# verdict. The module dir may be relative to the current directory: c-fix-at-cause runs one
# FORCED_CMD string at the base's worktree root and at the head's.
#
# --race adds -race immediately after "go test" and sets CGO_ENABLED=1. Non-race argv and
# environment are unchanged. Before a live race run, forced-run-test-file.py (kept beside this
# script; requires python3) finds the named top-level test's unique declaration among only the
# selected package's Go test files. --test-file, if given, must match that file. A missing or
# ambiguous declaration is exit 2. --race --parse requires --test-file because it has no source
# tree to check. Only a bare, non-hidden *_test.go filename is accepted, never a path.
# The selected attribution filename and the shell-escaped race command argv are printed on stderr.
#
# In race mode, exit 1 requires a named top-level FAIL, Go testing's
# "race detected during execution of test" diagnostic, and a source stack frame in the selected
# test file in every complete WARNING: DATA RACE report. Only source lines following stack
# symbols inside the report's opening/closing ================== lines count, not log mentions.
# An incomplete or unattributed report, a race alongside PASS, a diagnostic without a report,
# or a FAIL without a race is exit 2. A named PASS without a race remains exit 0 with the marker.
# The recorded assertion argument is still required but does not decide a race failure.
# All forbidden-output, build, crash, skip, missing-marker and --require rules still apply.
#
# Except for --wall termination, the verdict is read from the output alone, so --parse of a saved
# output gives the live one:
#
#   0  a line starts with "--- PASS: <TestName>", followed by a space or the line's end (never an
#      indented one), and the output holds the marker "FORCING FIRED: ", which every forcing patch
#      prints the first time its forcing runs;
#   1  a line starts with "--- FAIL: <TestName>" (the same rule), and the output holds the recorded
#      assertion text (a fixed string) and the marker;
#   2  with --forbid, any output line that holds a forbidden text, before every other rule;
#      every other end: bad arguments, a forcing.json or patch that cannot be read, a patch that
#      does not apply, a build failure, "no tests to run", a skip of the test, any line that
#      starts with "panic: " (a test timeout included, and even when a FAIL line was printed) or
#      "fatal error: ", no top-level PASS or FAIL line for the test (or both), no marker, a fail
#      without the recorded text, a pass in a package run that then failed (a "FAIL" line), and,
#      with --require, an output without the required log text.
#
# --wall <duration> runs go test under timeout --kill-after=30s <duration>. A timeout status of
# 124, or 137 after the kill, is exit 2 before every output rule and before --inverted.
# Stderr records --wall and the complete command argv. --wall has no meaning with --parse.
#
# --inverted swaps 0 and 1 (a planted defect that the base misses); 2 stays 2.
#
# --forbid '<text>' (a fixed string) turns every verdict into 2 when any output line holds that
# text, before --inverted, --require or any other verdict rule. The option may be given more than
# once; the reason names the text and the first matching line.
#
# --require '<log text>' (a fixed string) turns every verdict into 2 when the output lacks that
# text, with --inverted or not: it is how a run shows that the code took the path its forcing aims
# at, such as End's own log line 'delete its consumer: context deadline exceeded'. Only measuring
# runs and no-defect evidence take it; no control's FORCED_CMD does, since at the head the fix
# removes the path that prints the line.
#
# One line on stderr gives the reason.

set -u

marker='FORCING FIRED: '

usage() {
	[ $# -gt 0 ] && printf 'forced-run: %s\n' "$*" >&2
	cat >&2 <<'EOF'
usage: forced-run.sh [--inverted] [--race [--test-file <basename.go>]] [--timeout <d>] [--wall <duration>] [--require '<log text>'] [--forbid '<text>'] <module dir> <package> <TestName> '<recorded assertion text>' <forcing.json>
       forced-run.sh [--inverted] [--race --test-file <basename.go>] [--require '<log text>'] [--forbid '<text>'] --parse <output file> <TestName> '<recorded assertion text>'
EOF
	exit 2
}

die() {
	printf 'forced-run: exit 2: %s\n' "$*" >&2
	exit 2
}

# run_pattern prints go test's -run pattern for a test name: each slash-separated part, its regexp
# metacharacters escaped, anchored at both ends.
run_pattern() {
	local name=$1 part pattern="" escaped
	local -a parts
	IFS=/ read -r -a parts <<<"$name"
	for part in "${parts[@]}"; do
		escaped=$(printf '%s' "$part" | sed 's/[][\.*^$+?(){}|]/\\&/g')
		pattern+="${pattern:+/}^${escaped}\$"
	done
	printf '%s' "$pattern"
}

# verdict reads the output file $1 for test $2 and recorded text $3, applies --forbid before
# every other rule, then --inverted and --require, prints the one-line reason on stderr and exits
# with the status.
verdict() {
	local out=$1 name=$2 text=$3 facts code reason first_panic first_forbidden forbidden_line
	[ -r "$out" ] || die "cannot read the output file $out"
	facts=$(FR_NAME=$name FR_TEXT=$text FR_MARKER=$marker FR_REQUIRE=$require FR_TEST_FILE=$test_file awk '
		function starts(line, prefix,   c) {
			if (substr(line, 1, length(prefix)) != prefix) return 0
			c = substr(line, length(prefix) + 1, 1)
			return c == "" || c == " "
		}
		BEGIN {
			name = ENVIRON["FR_NAME"]; text = ENVIRON["FR_TEXT"]; marker = ENVIRON["FR_MARKER"]; require = ENVIRON["FR_REQUIRE"]
			test_file = ENVIRON["FR_TEST_FILE"]
			nforbid = ARGC - 2
			# Each text= prefix keeps a forbidden text from being read as an awk option.
			for (i = 1; i <= nforbid; i++) { forbidden[i] = substr(ARGV[i], 6); delete ARGV[i] }
			forbidden_text = forbidden_line = ""
			npass = nfail = nskip = nindent = npanic = nfatal = nnotests = nbuild = npkgfail = nmarker = ntext = nrequire = 0
			passline = failline = panicline = ""
			nrace = ncomplete = nunattributed = nracediag = badrace = inrace = blockframe = stack_symbol = 0
			previous = ""
		}
		{ sub(/\r$/, "") }
		{
			for (i = 1; i <= nforbid; i++) {
				if (index($0, forbidden[i])) {
					forbidden_text = forbidden[i]; forbidden_line = $0
					exit
				}
			}
		}
		{
			if (index($0, "WARNING: DATA RACE")) {
				nrace++
				if ($0 == "WARNING: DATA RACE" && previous == "==================" && !inrace) {
					inrace = 1; blockframe = stack_symbol = 0
				} else badrace = 1
			} else if (inrace && $0 == "==================") {
				ncomplete++
				if (!blockframe) nunattributed++
				inrace = stack_symbol = 0
			} else if (inrace) {
				if (stack_symbol && $0 ~ /^[ \t]+.+\.go:[0-9]+( \+0x[0-9a-fA-F]+)?[ \t]*$/) {
					frame = $0
					sub(/^[ \t]+/, "", frame)
					sub(/:[0-9]+( \+0x[0-9a-fA-F]+)?[ \t]*$/, "", frame)
					sub(/^.*\//, "", frame)
					if (frame == test_file) blockframe = 1
				}
				stack_symbol = ($0 ~ /^  [^ \t].*\(.*\)$/)
			}
			previous = $0
		}
		/^[ \t]+testing\.go:[0-9]+: race detected during execution of test[ \t]*$/ { nracediag++ }
		starts($0, "--- PASS: " name) { npass++; if (passline == "") passline = $0 }
		starts($0, "--- FAIL: " name) { nfail++; if (failline == "") failline = $0 }
		starts($0, "--- SKIP: " name) { nskip++ }
		{
			line = $0
			sub(/^[ \t]+/, "", line)
			if (line != $0 && (starts(line, "--- PASS: " name) || starts(line, "--- FAIL: " name) || starts(line, "--- SKIP: " name))) nindent++
		}
		/^panic: / { npanic++; if (panicline == "") panicline = $0 }
		/^fatal error: / { nfatal++; if (panicline == "") panicline = $0 }
		index($0, "testing: warning: no tests to run") { nnotests++ }
		index($0, "[build failed]") || index($0, "[setup failed]") { nbuild++ }
		/^FAIL$/ || /^FAIL\t/ { npkgfail++ }
		index($0, marker) { nmarker++ }
		index($0, text) { ntext++ }
		require != "" && index($0, require) { nrequire++ }
		END {
			printf "%d %d %d %d %d %d %d %d %d %d %d %d %d %d %d %d %d\n", npass, nfail, nskip, nindent, npanic, nfatal, nnotests, nbuild, npkgfail, nmarker, ntext, nrequire, nrace, ncomplete, nunattributed, nracediag, (badrace || inrace)
			print passline
			print failline
			print panicline
			print forbidden_text
			print forbidden_line
		}
	' "${forbid[@]/#/text=}" "$out") || die "cannot read the output file $out"
	local npass nfail nskip nindent npanic nfatal nnotests nbuild npkgfail nmarker ntext nrequire passline failline
	local nrace ncomplete nunattributed nracediag badrace
	{
		read -r npass nfail nskip nindent npanic nfatal nnotests nbuild npkgfail nmarker ntext nrequire nrace ncomplete nunattributed nracediag badrace
		IFS= read -r passline
		IFS= read -r failline
		IFS= read -r first_panic
		IFS= read -r first_forbidden
		IFS= read -r forbidden_line
	} <<<"$facts"
	if [ -n "$first_forbidden" ]; then
		die "the forbidden text \"$first_forbidden\" is in the output: \"$forbidden_line\" ($out)"
	fi

	if [ "$nbuild" -gt 0 ]; then
		code=2 reason="the build failed"
	elif [ "$npanic" -gt 0 ] || [ "$nfatal" -gt 0 ]; then
		code=2 reason="the test binary crashed: \"$first_panic\""
	elif [ "$nnotests" -gt 0 ]; then
		code=2 reason="go test ran no test (no tests to run)"
	elif [ "$nskip" -gt 0 ]; then
		code=2 reason="$name skipped"
	elif [ "$npass" -gt 0 ] && [ "$nfail" -gt 0 ]; then
		code=2 reason="the output holds both a PASS and a FAIL line for $name"
	elif [ "$npass" -eq 0 ] && [ "$nfail" -eq 0 ]; then
		if [ "$nindent" -gt 0 ]; then
			code=2 reason="no top-level PASS or FAIL line for $name: only an indented (subtest) one"
		else
			code=2 reason="no top-level PASS or FAIL line for $name"
		fi
	elif [ "$nmarker" -eq 0 ]; then
		code=2 reason="no \"$marker\" marker: the forcing never fired"
	elif [ "$race" -eq 1 ] && [ "$nrace" -gt 0 ]; then
		if [ "$badrace" -gt 0 ] || [ "$ncomplete" -ne "$nrace" ]; then
			code=2 reason="an incomplete or malformed WARNING: DATA RACE report"
		elif [ "$nunattributed" -gt 0 ]; then
			code=2 reason="a WARNING: DATA RACE report has no stack source frame in $test_file"
		elif [ "$nfail" -eq 0 ]; then
			code=2 reason="a WARNING: DATA RACE report without a named FAIL for $name"
		elif [ "$nracediag" -eq 0 ]; then
			code=2 reason="the race detected during execution of test diagnostic is not in the output"
		else
			code=1 reason="\"$failline\", a complete race report with a stack source frame in $test_file, Go testing's race diagnostic and the marker are in the output"
		fi
	elif [ "$race" -eq 1 ] && [ "$nracediag" -gt 0 ]; then
		code=2 reason="Go testing's race diagnostic without a WARNING: DATA RACE report"
	elif [ "$race" -eq 1 ] && [ "$nfail" -gt 0 ]; then
		code=2 reason="\"$failline\" without a WARNING: DATA RACE report"
	elif [ "$npass" -gt 0 ]; then
		if [ "$npkgfail" -gt 0 ]; then
			code=2 reason="\"$passline\", but the package run then failed (a FAIL line)"
		else
			code=0 reason="\"$passline\" and the marker are in the output"
		fi
	elif [ "$ntext" -gt 0 ]; then
		code=1 reason="\"$failline\", the recorded text and the marker are in the output"
	else
		code=2 reason="\"$failline\" at another text: the recorded text is not in the output"
	fi

	if [ "$inverted" -eq 1 ]; then
		case $code in
		0) code=1 reason="inverted: $reason" ;;
		1) code=0 reason="inverted: $reason" ;;
		*) reason="inverted: $reason" ;;
		esac
	fi
	if [ "$have_require" -eq 1 ]; then
		if [ "$nrequire" -eq 0 ]; then
			reason="the required log text \"$require\" is not in the output (without --require: exit $code: $reason)"
			code=2
		else
			reason="$reason; the required log text is in the output"
		fi
	fi
	printf 'forced-run: exit %d: %s (%s)\n' "$code" "$reason" "$out" >&2
	exit "$code"
}

inverted=0
race=0
test_file=""
have_test_file=0
timeout=""
wall=""
parse=""
have_parse=0
require=""
have_require=0
forbid=()
while [ $# -gt 0 ]; do
	case $1 in
	--inverted) inverted=1; shift ;;
	--race) race=1; shift ;;
	--test-file | --test-file=*)
		if [ "$1" = --test-file ]; then
			[ $# -ge 2 ] || usage "--test-file needs a basename.go"
			value=$2; shift 2
		else
			value=${1#--test-file=}; shift
		fi
		[ "$have_test_file" -eq 0 ] || usage "--test-file given twice"
		[[ "$value" =~ ^[a-zA-Z0-9][a-zA-Z0-9_.-]*_test\.go$ ]] || usage "--test-file must be a bare, non-hidden *_test.go filename"
		test_file=$value; have_test_file=1 ;;
	--timeout)
		[ $# -ge 2 ] || usage "--timeout needs a duration"
		timeout=$2; shift 2 ;;
	--timeout=*) timeout=${1#--timeout=}; shift ;;
	--wall | --wall=*)
		if [ "$1" = --wall ]; then
			[ $# -ge 2 ] || usage "--wall needs a duration"
			value=$2; shift 2
		else
			value=${1#--wall=}; shift
		fi
		[ -n "$value" ] || usage "the wall duration is empty"
		wall=$value ;;
	--parse)
		[ $# -ge 2 ] || usage "--parse needs an output file"
		parse=$2; have_parse=1; shift 2 ;;
	--require | --require=*)
		if [ "$1" = --require ]; then
			[ $# -ge 2 ] || usage "--require needs a log text"
			value=$2; shift 2
		else
			value=${1#--require=}; shift
		fi
		[ "$have_require" -eq 0 ] || usage "--require given twice"
		[ -n "$value" ] || usage "the required log text is empty"
		require=$value; have_require=1 ;;
	--forbid | --forbid=*)
		if [ "$1" = --forbid ]; then
			[ $# -ge 2 ] || usage "--forbid needs a text"
			value=$2; shift 2
		else
			value=${1#--forbid=}; shift
		fi
		[ -n "$value" ] || usage "the forbidden text is empty"
		forbid+=("$value") ;;
	--) shift; break ;;
	-*) usage "unknown option $1" ;;
	*) break ;;
	esac
done

[ "$have_test_file" -eq 0 ] || [ "$race" -eq 1 ] || usage "--test-file needs --race"

if [ "$have_parse" -eq 1 ]; then
	[ $# -eq 2 ] || usage "--parse takes <output file> <TestName> '<text>'"
	[ -z "$timeout" ] || usage "--timeout has no meaning with --parse"
	[ -z "$wall" ] || usage "--wall has no meaning with --parse"
	[ -n "$1" ] || usage "the test name is empty"
	[ -n "$2" ] || usage "the recorded assertion text is empty"
	if [ "$race" -eq 1 ]; then
		[ "$have_test_file" -eq 1 ] || usage "--race --parse needs --test-file"
		[[ "$1" =~ ^Test[[:alnum:]_]*$ ]] || usage "--race needs a top-level test name"
		printf 'forced-run: race attribution file: %s\n' "$test_file" >&2
	fi
	verdict "$parse" "$1" "$2"
fi

[ $# -eq 5 ] || usage "want 5 arguments, got $#"
module=$1 package=$2 name=$3 text=$4 forcing=$5
[ -n "$name" ] || usage "the test name is empty"
[ -n "$text" ] || usage "the recorded assertion text is empty"
package=${package#./}
package=${package%/}
[ -n "$package" ] || usage "the package is empty"

for tool in go jq patch; do
	command -v "$tool" >/dev/null 2>&1 || die "$tool is not on PATH"
done
if [ -n "$wall" ]; then
	command -v timeout >/dev/null 2>&1 || die "timeout is not on PATH"
fi

module_abs=$(cd -P -- "$module" 2>/dev/null && pwd -P) || die "no module directory $module (from $(pwd -P))"
[ -f "$module_abs/go.mod" ] || die "$module_abs has no go.mod"
if [ "$race" -eq 1 ]; then
	command -v python3 >/dev/null 2>&1 || die "python3 is not on PATH"
	dir=$(cd -P -- "$(dirname -- "$0")" && pwd -P) || die "cannot find the script's directory"
	test_file=$(python3 "$dir/forced-run-test-file.py" "$module_abs" "$package" "$name" "$test_file") ||
		die "cannot attribute $name to a unique test file"
	printf 'forced-run: race attribution file: %s\n' "$test_file" >&2
fi
[ -f "$forcing" ] || die "no forcing file $forcing"
forcing_dir=$(cd -P -- "$(dirname -- "$forcing")" && pwd -P) || die "cannot enter the directory of $forcing"

work=$(mktemp -d "${TMPDIR:-/tmp}/forced-run.XXXXXX") || die "mktemp failed"
entries="$work/entries.tsv"
jq -r '
	if type != "object" or length == 0 then error("forcing.json must be a non-empty object")
	else to_entries[]
		| if (.value | type) != "string" then error("the patch of \(.key) is not a string")
		  elif (.key + .value | test("[\t\n]")) then error("a tab or newline in \(.key)")
		  else "\(.key)\t\(.value)" end
	end' "$forcing" >"$entries" 2>"$work/jq.err" || die "cannot read $forcing: $(cat "$work/jq.err")"

overlay_lines="$work/overlay.tsv"
: >"$overlay_lines"
i=0
while IFS=$'\t' read -r rel patch_rel; do
	i=$((i + 1))
	case $rel in
	/* | '') die "forcing key \"$rel\" is not a path relative to the module" ;;
	esac
	case $patch_rel in
	/*) patch_file=$patch_rel ;;
	*) patch_file="$forcing_dir/$patch_rel" ;;
	esac
	[ -f "$patch_file" ] || die "no patch file $patch_file (for $rel)"
	target="$module_abs/$rel"
	copy_dir="$work/copy/$i"
	mkdir -p -- "$copy_dir" || die "mkdir $copy_dir failed"
	copy="$copy_dir/$(basename -- "$rel")"
	if [ -f "$target" ]; then
		cp -- "$target" "$copy" || die "cannot copy $target"
	elif [ ! -e "$target" ] && awk '
		/^--- / {
			originals++
			if ($0 !~ /^--- \/dev\/null([ \t]|$)/) bad = 1
		}
		/^\+\+\+ / { replacements++ }
		END { exit !(originals == 1 && replacements == 1 && !bad) }
	' "$patch_file"; then
		: >"$copy" || die "cannot create empty overlay input $copy"
	else
		die "this tree has no file $target to patch"
	fi
	if ! patch --forward --batch --fuzz=0 --no-backup-if-mismatch -r "$copy_dir/rejects" -- "$copy" <"$patch_file" >"$copy_dir/patch.log" 2>&1; then
		sed 's/^/forced-run: patch: /' "$copy_dir/patch.log" >&2
		die "the patch $patch_file does not apply to $target"
	fi
	sed 's/^/forced-run: patch: /' "$copy_dir/patch.log" >&2
	printf '%s\t%s\n' "$target" "$copy" >>"$overlay_lines"
done <"$entries"

overlay="$work/overlay.json"
jq -Rn '[inputs | split("\t") | {(.[0]): .[1]}] | add | {Replace: .}' <"$overlay_lines" >"$overlay" || die "cannot write $overlay"

pattern=$(run_pattern "$name")
cmd=(go test)
[ "$race" -eq 0 ] || cmd+=(-race)
cmd+=(-count=1 -v)
[ -z "$timeout" ] || cmd+=(-timeout "$timeout")
cmd+=("-overlay=$overlay" -run "$pattern" "./$package/")
if [ -n "$wall" ]; then
	printf 'forced-run: --wall %s\n' "$wall" >&2
	cmd=(timeout --kill-after=30s "$wall" "${cmd[@]}")
fi
out="$work/output.txt"
if [ "$race" -eq 1 ]; then
	printf 'forced-run: in %s: CGO_ENABLED=1 GOMAXPROCS=2' "$module_abs" >&2
	printf ' %q' "${cmd[@]}" >&2
	printf '\n' >&2
else
	printf 'forced-run: in %s: GOMAXPROCS=2 %s\n' "$module_abs" "${cmd[*]}" >&2
fi
printf 'forced-run: output: %s\n' "$out" >&2
if [ "$race" -eq 1 ]; then
	(cd -- "$module_abs" && CGO_ENABLED=1 GOMAXPROCS=2 "${cmd[@]}") >"$out" 2>&1
else
	(cd -- "$module_abs" && GOMAXPROCS=2 "${cmd[@]}") >"$out" 2>&1
fi
run_status=$?
printf 'forced-run: go test exited %d\n' "$run_status" >&2
if [ -n "$wall" ] && { [ "$run_status" -eq 124 ] || [ "$run_status" -eq 137 ]; }; then
	die "wall limit (--wall $wall) ended go test with status $run_status ($out)"
fi
verdict "$out" "$name" "$text"
