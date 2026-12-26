#!/usr/bin/env bash
# The executed reference of c-stored-equals-fresh, from the repository's own test targets.
#
#   tools/testkeys/check/storedfresh/bazelref.sh <commit> <labels.tsv> <workdir>
#
# The expected subtests are those "that an unchanged, uncached full run reports". No --script or
# --go build Job can make such a run for a program that needs a service: the runner starts
# PostgreSQL and NATS only for a manifest-backed Job, and `ad0ac473f84` (2026-12-24, #11787)
# deleted .github/ci-images.yaml from main, so no commit of main since then holds one, the ten of
# this window among them. Other branches add the file back and do get the servers, but that is no
# help here: the reference must run AT each window commit, which has none. Bazel's rules bring each
# target's services, so the reference is `bazel test` at the commit itself: the Job's --ref is
# <commit>, never the head of the tool.
#
# labels.tsv holds the targets that exist AT <commit>, one row per program and variant:
#
#   <./package dir>	<variant>	<label>[ <label>...]	<import path>	go|script
#
# TWO Jobs per commit, because the targets take their arguments in two ways. A target of the
# standard Go macros runs its test binary through bazel/go/wrapper.sh, which passes its arguments
# on, so `--test-arg -test.v` reaches the binary and the log holds every name. A `with_tools_test`
# or `dispatch_build_test` runs a script that reads its own positional arguments
# (packages/envoy/scripts/forced-order-run.sh takes five and then its packages), and
# `forced-order.sh` ends with usage on any `-*` it does not know: those run with no --test-arg.
#
# The two kinds of log are read in two ways, and both tie every name to one program:
#
#   go      the log is the test binary's own output, one program a target: `go tool test2json`.
#   script  one target runs several programs (forced_order_linked_test runs five), so the log is
#           read by the package each name belongs to, which the script's own `test2json -p <import
#           path>` wrote. check/storedfresh/scriptref.py keeps that program's part and no other.
#
# A program split into parts names every part, and the names of the program are the union of what
# its parts report. A part with no log leaves the program without a complete reference, so its
# status is `missing` and compare.py reports the program incomplete with the parts that lack one.
#
# The build runner refuses a label that is no test rule, and refuses the whole Job before any test
# runs, so one such word would cost the reference of every program of the commit. Each refusal
# names its label: the label is dropped, written to refused.<kind>, and the Job is started again.
#
# This runs on the box that reaches the build service, not inside a Job.
set -uo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
usage='usage: bazelref.sh <commit> <labels.tsv> <workdir>'
commit=${1:?$usage}
labels_file=${2:?$usage}
W=${3:?$usage}
[[ $commit =~ ^[0-9a-f]{40}$ ]] || { echo "FATAL: '$commit' is no full commit hash" >&2; exit 64; }

runner=${SF_RUNNER:-/opt/legion-remote-test/legion-remote-test.sh}
mkdir -p "$W/inventory/$commit" "$W/logs" "$W/bazel/$commit" || exit 70
say() { printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*"; }

mapfile -t rows < <(grep -v '^#' "$labels_file" | grep -v '^$')
((${#rows[@]})) || { say "FATAL: $labels_file names no program"; exit 70; }

# A row's third column can hold something that is no Bazel label: the inventory records there how a
# program is built where no test target builds it, such as a line of a Dockerfile. The runner
# refuses such a word and makes no Job at all, so each is dropped here and the programs that have
# nothing left are named; compare.py reports them incomplete, and the other programs still run.
bad=()
for kind in go script; do
	list=$W/bazel/$commit/labels.$kind
	[ -s "$list" ] && continue
	: >"$list"
	for row in "${rows[@]}"; do
		# A tab is an IFS whitespace character, so `read` with IFS=tab collapses a run of them
		# and a row with an empty field is read one field short: the kind of a row that names
		# no target would arrive in the labels. The unit separator is no whitespace, so each
		# field keeps its place, empty or not.
		IFS=$'\x1f' read -r _ _ row_labels _ row_kind <<<"${row//$'\t'/$'\x1f'}"
		[ "${row_kind:-go}" = "$kind" ] || continue
		for label in $row_labels; do
			if [[ $label =~ ^//[A-Za-z0-9._+/-]+:[A-Za-z0-9._+/=,@~-]+$ ]]; then
				echo "$label" >>"$list"
			else
				bad+=("$label")
			fi
		done
	done
	sort -u -o "$list" "$list"
done
if ((${#bad[@]})); then
	say "${#bad[@]} word(s) of $labels_file are no Bazel label, so no Job runs them: ${bad[*]}"
fi
say "$commit: ${#rows[@]} program(s), $(wc -l <"$W/bazel/$commit/labels.go") go label(s), $(wc -l <"$W/bazel/$commit/labels.script") script label(s)"

# leg <kind>: the Job of one kind of target, with every refused label dropped and the Job started
# again. Writes $W/bazel/$commit/artifacts.<kind>.tar.gz, or leaves it absent.
leg() {
	# One name a statement: bash expands every word of one `local` before it assigns any of them,
	# so a second name on the same line would read $kind as unset.
	local kind=$1
	local list=$W/bazel/$commit/labels.$kind
	local archive=$W/bazel/$commit/artifacts.$kind.tar.gz
	local refused=$W/bazel/$commit/refused.$kind
	[ ! -s "$archive" ] || { say "$commit $kind: the archive is already here"; return 0; }
	[ -f "$refused" ] || : >"$refused"
	local try=0 status object log bad_label
	local -a labels args extra
	while :; do
		mapfile -t labels <"$list"
		((${#labels[@]})) || { say "$commit $kind: no label is left to run"; return 1; }
		args=()
		for label in "${labels[@]}"; do args+=(--bazel "$label"); done
		extra=()
		[ "$kind" != go ] || extra=(--test-arg -test.v)
		log=$W/logs/bazel-$kind-$commit.$try.log
		say "$commit $kind: Job $try over ${#labels[@]} label(s)"
		"$runner" --owner "${SF_OWNER:-sami}" --project "${SF_PROJECT:-infra}" --ref "$commit" \
			--deadline "${SF_BAZEL_DEADLINE:-43200}" --expect-secs "${SF_BAZEL_EXPECT:-21600}" \
			--mem "${SF_BAZEL_MEM:-32Gi}" --work-disk "${SF_BAZEL_DISK:-64Gi}" \
			--out "$log" --tail 40 "${extra[@]}" "${args[@]}"
		status=$?
		say "$commit $kind: the Job of try $try exited $status"
		bad_label=$(sed -nE 's#^legion-remote-test: --bazel: (//[^ ]+) is no test rule.*#\1#p' "$log" | tail -n 1)
		if [ -n "$bad_label" ] && ((try < ${SF_BAZEL_TRIES:-25})); then
			printf '%s\tthe runner refused it: no test rule of that name at this commit\n' "$bad_label" >>"$refused"
			grep -vxF "$bad_label" "$list" >"$list.next" && mv "$list.next" "$list"
			say "$commit $kind: dropped $bad_label, which is no test rule here; starting again"
			try=$((try + 1))
			continue
		fi
		object=$(sed -nE 's#.*--bazel: stored (gs://[^,]+/artifacts\.tar\.gz),.*#\1#p' "$log" | tail -n 1)
		if [ -z "$object" ]; then
			say "$commit $kind: the log names no stored artifacts, so this leg has no test log"
			return 1
		fi
		gcloud storage cp --no-user-output-enabled "$object" "$archive.part" &&
			mv "$archive.part" "$archive" || { say "$commit $kind: cannot take $object"; return 1; }
		say "$commit $kind: took $object"
		return 0
	done
}

for kind in go script; do
	tree=$W/bazel/$commit/tree.$kind
	if leg "$kind"; then
		rm -rf "$tree"
		mkdir -p "$tree"
		tar -xzf "$W/bazel/$commit/artifacts.$kind.tar.gz" -C "$tree" ||
			{ say "FATAL: cannot unpack the $kind archive of $commit"; exit 70; }
	else
		say "$commit: the $kind leg made no archive; every program it would answer is incomplete"
	fi
done

# Each run of a target is <package>/<target>/test.log, or test.log under shard_N_of_M beside it.
incomplete=0
for row in "${rows[@]}"; do
	IFS=$'\x1f' read -r dir variant row_labels import_path row_kind <<<"${row//$'\t'/$'\x1f'}"
	row_kind=${row_kind:-go}
	tree=$W/bazel/$commit/tree.$row_kind
	out=$W/inventory/$commit/$(echo "${dir#./}" | tr '/' '_').$variant
	: >"$out.run.jsonl"
	: >"$out.run.from"
	missing=()
	if [ "$row_kind" = script ] && [ -z "$import_path" ]; then
		missing+=("no import path, so no name of these logs can be tied to this program")
		row_labels=""
	fi
	for label in $row_labels; do
		target=${label#//}
		mapfile -t logs < <(find "$tree/ordinary/testlogs/${target/://}" -name test.log 2>/dev/null | sort)
		if ((${#logs[@]} == 0)); then
			missing+=("$label")
			continue
		fi
		for f in "${logs[@]}"; do
			echo "$label	${f#"$tree"/}" >>"$out.run.from"
			if [ "$row_kind" = script ]; then
				python3 "$here/scriptref.py" "$import_path" "$f" >>"$out.run.jsonl" || missing+=("$label")
			else
				go tool test2json -t -p "${dir#./}" <"$f" >>"$out.run.jsonl" || missing+=("$label")
			fi
		done
	done
	echo "$commit" >"$out.runfrom"
	if ((${#missing[@]})) || [ -z "$row_labels" ]; then
		echo missing >"$out.run.status"
		echo "no test log at $commit for: ${missing[*]:-this program, which names no label}" >"$out.run.err"
		say "NO COMPLETE REFERENCE: $dir $variant: ${missing[*]:-no label}"
		incomplete=$((incomplete + 1))
	else
		echo 0 >"$out.run.status"
	fi
done
say "$commit: ${#rows[@]} program(s), $incomplete without a complete reference"
exit $((incomplete > 0))
