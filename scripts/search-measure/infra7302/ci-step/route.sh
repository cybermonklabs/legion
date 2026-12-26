#!/usr/bin/env bash
set -uo pipefail
export LC_ALL=C

usage='usage: route.sh HEAD RUN_ID [--dry-run] | --pack-analysis HISTORICAL_INPUT_DIR NEW_STAGE_DIRECTORY'
refuse() {
	printf 'route.sh: %s\n' "$1" >&2
	exit "${2:-2}"
}
pack_analysis() {
	(($# == 2)) || refuse 'usage: route.sh --pack-analysis HISTORICAL_INPUT_DIR NEW_STAGE_DIRECTORY' 64
	local retained=$1 stage=$2 input=$2/input here tarball
	local -a members
	here=$(dirname "$(realpath "${BASH_SOURCE[0]}")") || exit 2
	[[ $(sha256sum "$retained/SHA256SUMS" | cut -d' ' -f1) == 4fd538c9cbe1e7a088a141df1fd7bc3b2d6a46d18b80558789fe76f9adae18fe ]] ||
		refuse "historical input manifest does not match the reviewed input"
	(cd "$retained" && sha256sum --strict -c SHA256SUMS) || refuse "historical input bytes changed"
	mkdir "$stage" && mkdir "$input" || refuse "staging requires a new directory"
	cp "$here/job.sh" "$here/checkpoint.py" "$input/" &&
		cp "$retained"/{patterns-build,patterns-test,flags-build,flags-test}.txt "$input/" || exit 2
	printf '%s\n' '//packages/envoy/scripts:issue_create_producer' >"$input/patterns-analysis.txt" || exit 2
	awk '/^docker_start\(\)/ {exit}
		$0 == ": >\"$out/steps.tsv\"" {next}
		{print}
		$0 == "\tfacts+=(\"$*\")" {print "\tprintf '\''%s\\n'\'' \"$*\" >>\"$out/setup-facts.txt\""}' \
		"$here/job.sh" >"$input/setup.sh" || exit 2
	cat >>"$input/setup.sh" <<'SH'
bazel build "${flags_build[@]}" --nobuild --verbose_failures \
	--target_pattern_file="$in/patterns-analysis.txt" --build_event_json_file="$out/build.json"
analysis_rc=$?
printf '%s\n' "$analysis_rc" >"$out/analysis-command.exit"
exit "$analysis_rc"
SH
	awk '/^step sums / {exit} {print}' "$here/job.sh" >"$input/analysis.sh" || exit 2
	cat >>"$input/analysis.sh" <<'SH'
export analysis_only=1 BAZELISK_HOME=$work/bazelisk PATH=$work/bin:$PATH
[[ $head == cec62c7d00bba768f7f602e178f810bfc998d88e ]] || stop "diagnostic head must be cec62c7d00bba768f7f602e178f810bfc998d88e" 2
fact "setup/analysis only: //packages/envoy/scripts:issue_create_producer; no target actions or tests; test Docker startup omitted"
fact "setup and analysis share an 1800s inner bound, then at most 10s to kill; checkpoint puts are bounded separately at 900s plus 10s each"
actual_head=$(git rev-parse HEAD) || actual_head=
run_analysis() { timeout --kill-after=10s 1800s bash "$in/setup.sh" "$head" "$input_pin"; }
step build run_analysis
build_rc=$?
export DIAGNOSTIC_STORE=${RT_STORE:-} RT_STORE=$in/store-bounded.sh
checkpoint build "$build_rc"
if [[ -f $out/setup-facts.txt ]]; then
	while IFS= read -r setup_fact; do facts+=("$setup_fact"); done <"$out/setup-facts.txt"
fi
fact "setup/analysis supervisor raw exit $build_rc; exact Bazel exit is analysis-command.exit only if observed; timeout is not a Bazel verdict"
step shutdown timeout --kill-after=10s 60s bazel shutdown
if [[ -f $out/build.json && -n $(tail -c 1 "$out/build.json") ]]; then
	fact "build.json ends in a partial event; the raw file is retained unchanged and only its final partial line is excluded from the summary"
fi
step build-summary timeout --kill-after=10s 120s bash "$in/build-summary.sh" "$out" "$work"
summary_rc=$?
if [[ $summary_rc == 0 && -s $work/build.read.json ]]; then
	cp "$work/build.read.json" "$out/build-summary.json" || fact "could not retain the parsed build summary"
else
	rm -f "$work/build.read.json"
	fact "no parsed build summary is available (summary exit $summary_rc); inspect the unchanged raw build.json and build-summary.log"
fi
job_rc=$build_rc
summarize
exit "$job_rc"
SH
	{
		printf '%s\n' '#!/usr/bin/env bash' 'set -uo pipefail' 'out=$1 work=$2'
		awk '/^events\(\) \{/ {inside=1} inside {print} inside && /^}$/ {exit}' "$here/job.sh"
		awk '/^if \[\[ -f \$out\/build.json \]\]; then$/ {inside=1}
			inside && /^if \[\[ -f \$out\/bep.json \]\]; then$/ {exit}
			inside {sub(/ \|\| fact "build.json could not be read"$/, ""); print}' "$here/job.sh"
	} >"$input/build-summary.sh" || exit 2
	cat >"$input/store-bounded.sh" <<'SH'
#!/usr/bin/env bash
set -uo pipefail
exec timeout --kill-after=10s 900s "${DIAGNOSTIC_STORE:?original RT_STORE is unavailable}" "$@"
SH
	members=(job.sh checkpoint.py patterns-build.txt patterns-test.txt flags-build.txt flags-test.txt
		patterns-analysis.txt setup.sh analysis.sh build-summary.sh store-bounded.sh)
	(cd "$input" && sha256sum "${members[@]}" >SHA256SUMS &&
		chmod 0644 "${members[@]}" SHA256SUMS && chmod 0755 store-bounded.sh) || exit 2
	tarball=$stage/route-input.tar.gz
	tar --sort=name --owner=0 --group=0 --numeric-owner --mtime=@0 -C "$input" \
		-cf - "${members[@]}" SHA256SUMS | gzip -n >"$tarball" || exit 2
	printf 'source-only diagnostic pack; no upload or runner invocation:\n'
	(cd "$input" && cat SHA256SUMS && sha256sum SHA256SUMS)
	sha256sum "$tarball"
}
if [[ ${1:-} == --pack-analysis ]]; then
	shift
	pack_analysis "$@"
	exit "$?"
fi
(($# == 2 || $# == 3)) || refuse "$usage" 64
head=$1 run=$2 dry=()
[[ $head =~ ^[0-9a-f]{40}$ && $run =~ ^[1-9][0-9]*$ ]] || refuse "$usage (HEAD: 40 lower-case hex; RUN_ID: a workflow run id)" 64
if (($# == 3)); then
	[[ $3 == --dry-run ]] || refuse "$usage" 64
	dry=(--dry-run)
fi
here=$(dirname "$(realpath "${BASH_SOURCE[0]}")") || exit 2
repo=/legion/repos/github.com/cybermonklabs/legion
head12=${head:0:12}
runner=${LEGION_REMOTE_TEST:?the pod names the remote runner in LEGION_REMOTE_TEST}
runner_sha256=${RUNNER_SHA256:?set the explicitly reviewed deployment runner SHA-256}
[[ $(sha256sum "$runner" | cut -d' ' -f1) == "$runner_sha256" ]] ||
	refuse "$runner is not the runner reviewed for this script (sha256 $runner_sha256); review it first"

# Legion's gh refuses to run inside a worktree of a repository that sets extensions.worktreeconfig.
gh_outside() { (cd / && gh "$@"); }
run_info=$(gh_outside api "repos/cybermonklabs/legion/actions/runs/$run" --jq '[.head_sha, .path, .status, (.conclusion // "none")] | @tsv') ||
	refuse "cannot read run $run of cybermonklabs/legion"
IFS=$'\t' read -r run_head run_path run_status run_conclusion <<<"$run_info"
[[ ${run_path%%@*} == .github/workflows/ci.yaml ]] || refuse "run $run is a run of $run_path, not of .github/workflows/ci.yaml"
[[ $run_head == "$head" ]] || refuse "run $run is at $run_head, not at $head"
printf 'run %s: ci.yaml at %s, %s, conclusion %s\n' "$run" "$run_head" "$run_status" "$run_conclusion"

git -C "$repo" fetch -q origin "$head" || refuse "cannot fetch $head into $repo"
ci_yaml=$(git -C "$repo" show "$head:.github/workflows/ci.yaml") || refuse "cannot read .github/workflows/ci.yaml at $head"
step=$(awk '/^      - name: / { inside = ($0 == "      - name: Build and test") } inside { printf "%d\t%s\n", NR, $0 }' <<<"$ci_yaml")
[[ -n $step ]] || refuse "ci.yaml at $head has no step named Build and test"

expected_build=(
	'bazel build "${bazel_flags[@]}" "$patterns" --build_tag_filters=-manual \'
	'--build_event_json_file="$BEP_DIR/build.json" \'
	'--execution_log_compact_file="$BEP_DIR/build-exec.binpb.zst"'
)
expected_test=(
	'bazel test "${bazel_flags[@]}" "$patterns" --build_tests_only \'
	'--test_tag_filters=-manual --test_size_filters=small --test_timeout=60,300,900,4200 \'
	'--build_event_json_file="$BEP_DIR/bep.json" \'
	'--execution_log_compact_file="$BEP_DIR/test-exec.binpb.zst" || status=$?'
)
check_command() {
	local name=$1 start n line
	local -n want=$2 got=$3
	start=$(awk -F'\t' -v p="bazel $name " '{ t = $2; sub(/^ +/, "", t) } index(t, p) == 1 { print $1 }' <<<"$step")
	[[ $start =~ ^[0-9]+$ ]] || refuse "ci.yaml at $head: the Build and test step has no single line that starts 'bazel $name '"
	got=()
	for ((n = 0; n < ${#want[@]}; n++)); do
		line=$(sed -n "$((start + n))p" <<<"$ci_yaml")
		line=${line#"${line%%[! ]*}"}
		[[ $line == "${want[n]}" ]] ||
			refuse "ci.yaml at $head, line $((start + n)), reads '$line'; route.sh expects '${want[n]}'"
		got+=("$line")
	done
}
ci_flags() {
	local -n lines=$1
	local -a words
	local w
	read -ra words <<<"${lines[*]}"
	for w in "${words[@]}"; do
		case $w in
		--build_event_json_file=* | --execution_log_compact_file=*) ;;
		--*) printf '%s\n' "$w" ;;
		esac
	done
}
check_command build expected_build ci_build
check_command test expected_test ci_test
mapfile -t build_only < <(ci_flags ci_build)
mapfile -t test_only < <(ci_flags ci_test)

work=$(mktemp -d /legion/scratch/tmp/ci-step-route.XXXXXX) || exit 2
input=$work/input
mkdir -p "$input" || exit 2
printf 'work directory: %s\n' "$work"
gh_outside run download "$run" -R cybermonklabs/legion -n bazel-bep -D "$work/bep" ||
	refuse "cannot download the bazel-bep artifact of run $run"

# In proto3 JSON a default value is left out: an absent test status is NO_STATUS.
read_events='
def target: .id | to_entries[0].value | objects | .label // null;
reduce inputs as $e (
	{command: null, events: 0, patterns: [], explicit: null, commit: null, configured: 0,
	 completed: 0, summaries: {}, attempts: {}, test_aborted: {}, aborted: {}, build_failed: []};
	.events += 1
	| if $e.started then .command = $e.started.command else . end
	| if $e.id.pattern and ($e.aborted | not) then .patterns += $e.id.pattern.pattern else . end
	| if $e.optionsParsed then .explicit = $e.optionsParsed.explicitCmdLine else . end
	| if $e.buildMetadata then .commit = $e.buildMetadata.metadata.COMMIT_SHA else . end
	| if $e.configured then .configured += 1 else . end
	| if $e.completed then .completed += 1 else . end
	| if $e.testSummary then .summaries[$e.id.testSummary.label] = ($e.testSummary.overallStatus // "NO_STATUS") else . end
	| if $e.testResult then .attempts[$e.id.testResult.label] += [$e.testResult.status // "NO_STATUS"] else . end
	| if $e.aborted then .aborted[($e.id | keys[0]) + " " + ($e.aborted.reason // "UNKNOWN")] += 1 else . end
	| if $e.aborted and ($e.id.testSummary or $e.id.testResult)
	  then .test_aborted[$e | target] += [$e.aborted.reason // "UNKNOWN"] else . end
	| if ($e.completed and ($e.completed.success | not))
		or (($e.aborted.reason // "") | IN("ANALYSIS_FAILURE", "LOADING_FAILURE"))
	  then .build_failed += [$e | target // empty] else . end
)'
# A stop can leave a partial final event without a newline.
read_invocation() {
	if [[ -n $(tail -c 1 "$1") ]]; then
		printf 'route.sh: %s ends inside an event; its last, partial line is left out\n' "${1##*/}" >&2
		sed '$d' "$1" | jq -n "$read_events"
	else
		jq -n "$read_events" "$1"
	fi
}
build_inv="" test_inv=""
for f in build.json bep.json; do
	[[ -f $work/bep/$f ]] || continue
	read_invocation "$work/bep/$f" >"$work/$f.read.json" || refuse "cannot read the build events of $f"
	command=$(jq -r '.command // "none"' "$work/$f.read.json")
	printf '%s: the bazel %s invocation, %s events\n' "$f" "$command" "$(jq .events "$work/$f.read.json")"
	case $command in
	build) [[ -z $build_inv ]] || refuse "the artifact holds two bazel build invocations"; build_inv=$work/$f.read.json ;;
	test) [[ -z $test_inv ]] || refuse "the artifact holds two bazel test invocations"; test_inv=$work/$f.read.json ;;
	*) refuse "$f holds a bazel '$command' invocation, neither build nor test" ;;
	esac
done
[[ -n $build_inv ]] || refuse "the bazel-bep artifact of run $run holds no bazel build invocation"

for inv in "$build_inv" ${test_inv:+"$test_inv"}; do
	commit=$(jq -r '[.explicit[]? | select(startswith("--build_metadata=COMMIT_SHA=")) | ltrimstr("--build_metadata=COMMIT_SHA=")] | join(" ")' "$inv")
	[[ $commit == "$head" ]] || refuse "the $(jq -r .command "$inv") invocation names --build_metadata=COMMIT_SHA '$commit', not $head"
	metadata=$(jq -r '.commit // ""' "$inv")
	[[ -z $metadata || $metadata == "$head" ]] || refuse "the $(jq -r .command "$inv") invocation's build metadata names COMMIT_SHA $metadata, not $head"
done

jq -r '.patterns[]' "$build_inv" >"$work/selection.txt"
selected=$(wc -l <"$work/selection.txt")
((selected > 0)) || refuse "the bazel build invocation has no target pattern"
if [[ -n $test_inv ]]; then
	cmp -s "$work/selection.txt" <(jq -r '.patterns[]' "$test_inv") ||
		refuse "the bazel test invocation's target patterns are not the bazel build invocation's"
fi

given='["PASSED", "FLAKY", "FAILED", "TIMEOUT", "REMOTE_FAILURE", "FAILED_TO_BUILD"]'
: >"$work/ci-recorded.tsv"
: >"$work/ci-cut.tsv"
if [[ -n $test_inv ]]; then
	jq -r --argjson given "$given" '.summaries | to_entries[] | select(.value | IN($given[])) | "\(.key)\t\(.value)"' \
		"$test_inv" | sort >"$work/ci-recorded.tsv"
	jq -r --argjson given "$given" 'def listed($xs): $xs // [] | join(",") | if . == "" then "none" else . end;
		. as $r | (.summaries | keys) + (.attempts | keys) + (.test_aborted | keys) | unique[]
		| . as $l | ($r.summaries[$l] // "none") as $s
		| select($s | IN($given[]) | not)
		| "\($l)\tsummary \($s)\tattempts \(listed($r.attempts[$l]))\taborted \(listed($r.test_aborted[$l]))"' \
		"$test_inv" | sort >"$work/ci-cut.tsv"
fi
jq -r '.build_failed[]' "$build_inv" ${test_inv:+"$test_inv"} | sort -u >"$work/ci-build-failed.txt"
recorded=$(wc -l <"$work/ci-recorded.tsv")
{
	cat "$work/selection.txt"
	cut -f1 "$work/ci-recorded.tsv" | sed 's/^/-/'
} >"$input/patterns-test.txt"
cp "$work/selection.txt" "$input/patterns-build.txt"

# explicitCmdLine excludes rc options; paths of CI's runner have no meaning in the pod.
jq -r '.explicit[]' "$build_inv" >"$work/explicit-build.txt"
grep -v -e '^--target_pattern_file=' -e '^--build_event_json_file=' -e '^--execution_log_compact_file=' \
	"$work/explicit-build.txt" >"$input/flags-build.txt"
while IFS= read -r flag; do
	[[ $flag == --* ]] || refuse "the bazel build invocation's command line holds '$flag', which is no flag"
	[[ $flag != *=/* && $flag != */home/runner* ]] || refuse "the step's flag $flag names a path of CI's runner"
done <"$input/flags-build.txt"
for flag in "${build_only[@]}"; do
	grep -qxF -e "$flag" "$input/flags-build.txt" || refuse "the bazel build invocation lacks ci.yaml's flag $flag"
done
{
	grep -vxF -f <(printf '%s\n' "${build_only[@]}") "$input/flags-build.txt"
	printf '%s\n' "${test_only[@]}"
} >"$input/flags-test.txt"
if [[ -n $test_inv ]]; then
	cmp -s <(sort "$input/flags-test.txt") <(jq -r '.explicit[]' "$test_inv" |
		grep -v -e '^--target_pattern_file=' -e '^--build_event_json_file=' -e '^--execution_log_compact_file=' | sort) ||
		refuse "the bazel test invocation's flags are not the bazel build invocation's with ci.yaml's test flags"
fi
# More concurrent server/browser tests can starve each other past their existing bounds.
if [[ -n ${ROUTE_LOCAL_TEST_JOBS:-} ]]; then
	[[ $ROUTE_LOCAL_TEST_JOBS =~ ^[1-9][0-9]*$ ]] || refuse "ROUTE_LOCAL_TEST_JOBS is '$ROUTE_LOCAL_TEST_JOBS', not a positive whole number" 64
	printf -- '--local_test_jobs=%s\n' "$ROUTE_LOCAL_TEST_JOBS" >>"$input/flags-test.txt"
fi

printf 'selected target patterns: %s\n' "$selected"
printf 'labels CI recorded a test status for: %s (ci-recorded.tsv); labels the stop cut: %s (ci-cut.tsv)\n' \
	"$recorded" "$(wc -l <"$work/ci-cut.tsv")"
printf 'targets CI failed to build: %s (ci-build-failed.txt)\n' "$(wc -l <"$work/ci-build-failed.txt")"
for inv in "$build_inv" ${test_inv:+"$test_inv"}; do
	jq -r '"bazel \(.command): \(.configured) targets configured, \(.completed) completed, \([.aborted[]] | add // 0) aborted events"' "$inv"
	jq -r '.aborted | to_entries[] | "\(.key) \(.value)"' "$inv" | while read -r kind reason n; do
		case $reason in
		USER_INTERRUPTED) meaning="Bazel was interrupted, as the step's stop interrupts it, before it reported this" ;;
		TIME_OUT) meaning="the invocation hit a time limit before it reported this" ;;
		INCOMPLETE) meaning="Bazel ended before it reported this event, which it had announced" ;;
		ANALYSIS_FAILURE | LOADING_FAILURE) meaning="the target failed to load or analyze: a build failure CI recorded" ;;
		SKIPPED) meaning="Bazel skipped the target, as --skip_incompatible_explicit_targets skips an incompatible one" ;;
		NO_ANALYZE | NO_BUILD) meaning="the command was not to analyze or build it" ;;
		*) meaning="Bazel gives no further reason" ;;
		esac
		printf '  aborted %s %s: %s; %s\n' "$kind" "$reason" "$n" "$meaning"
	done
	if [[ $(jq '.aborted | length' "$inv") == 0 && $(jq '.configured > .completed' "$inv") == true ]]; then
		printf '  no aborted event: Bazel ended without reporting the targets it configured and did not complete, so they have no result\n'
	fi
done
printf 'flags-build.txt:\n'
sed 's/^/  /' "$input/flags-build.txt"
printf 'flags-test.txt:\n'
sed 's/^/  /' "$input/flags-test.txt"

cp "$here/job.sh" "$here/checkpoint.py" "$input/" || exit 2
members=(job.sh checkpoint.py patterns-build.txt patterns-test.txt flags-build.txt flags-test.txt)
(cd "$input" && sha256sum "${members[@]}" >SHA256SUMS) || exit 2
tarball=$work/route-input.tar.gz
tar --sort=name --owner=0 --group=0 --numeric-owner --mtime=@0 -C "$input" -cf - "${members[@]}" SHA256SUMS |
	gzip -n >"$tarball" || exit 2
sha256=$(sha256sum "$tarball" | cut -d' ' -f1)
bytes=$(stat -c %s "$tarball")

object=infra7302/ci-step/$head12-$run/route-input.tar.gz
url=gs://theorem-build-io/in/$object
gcloud storage cp "$tarball" "$url" || refuse "cannot upload $url"
described=$(gcloud storage objects describe "$url" --format=json) || refuse "cannot describe $url"
generation=$(jq -r '.generation // ""' <<<"$described")
stored_bytes=$(jq -r '.size // ""' <<<"$described")
[[ $generation =~ ^[1-9][0-9]*$ ]] || refuse "$url answers generation '$generation'"
[[ $stored_bytes == "$bytes" ]] || refuse "$url#$generation holds $stored_bytes bytes, not $bytes"
stored_sha256=$(gcloud storage cat "$url#$generation" | sha256sum | cut -d' ' -f1)
[[ $stored_sha256 == "$sha256" ]] || refuse "$url#$generation holds sha256 $stored_sha256, not $sha256"
printf 'input: %s generation %s, %s bytes, sha256 %s\n' "$url" "$generation" "$stored_bytes" "$stored_sha256"

log=$here/remote-ci-step-$head12${dry:+-dry-run}.log
# shellcheck disable=SC2016
sh_command='tar -xzf "$RT_INPUTS/route" -C "$RT_INPUTS" && bash "$RT_INPUTS/job.sh" '$head' route='$object'#'$generation'@'$sha256
bash "$runner" "${dry[@]}" \
	--ref "$head" --input "route=$object#$generation@$sha256" \
	--class build-nosandbox --one-shot --request-limits \
	--owner engineering --project infra \
	--cpus 32 --mem 96Gi --work-disk 400Gi --deadline 21600 --expect-secs 7200 \
	--artifacts /work/out \
	--title "INFRA-7302 ci-step route at $head12" \
	--out "$log" \
	--sh "$sh_command"
rc=$?
if ((${#dry[@]})); then
	[[ -f ${log%.log}.job.json ]] || refuse "the runner's dry run left no rendered Job at ${log%.log}.job.json (exit $rc)"
	printf 'rendered Job: %s (runner exit %s)\n' "${log%.log}.job.json" "$rc"
fi
exit "$rc"
