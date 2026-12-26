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
#   <./package dir>	<variant>	<label>[ <label>...]
#
# A program split into parts names every part, and the names of the program are the union of what
# its parts report. A part with no log leaves the program without a complete reference, so its
# status is `missing` and compare.py reports the program incomplete with the parts that lack one.
#
# This runs on the box that reaches the build service, not inside a Job.
set -uo pipefail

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
mapfile -t labels < <(printf '%s\n' "${rows[@]}" | cut -f3 | tr ' ' '\n' | grep . | sort -u)
# A row's third column can hold something that is no Bazel label: the inventory records there how a
# program is built where no test target builds it, such as a line of a Dockerfile. The runner
# refuses such a word and makes no Job at all, so each is dropped here and the programs that have
# nothing left are named; compare.py reports them incomplete, and the other programs still run.
bad=()
for label in "${labels[@]}"; do
	[[ $label =~ ^//[A-Za-z0-9._+/-]+:[A-Za-z0-9._+/=,@~-]+$ ]] || bad+=("$label")
done
if ((${#bad[@]})); then
	say "${#bad[@]} word(s) of $labels_file are no Bazel label, so no Job runs them: ${bad[*]}"
	mapfile -t labels < <(printf '%s\n' "${labels[@]}" | grep -vxF -f <(printf '%s\n' "${bad[@]}"))
fi
((${#labels[@]})) || { say "FATAL: $labels_file names no Bazel label"; exit 70; }
args=()
for label in "${labels[@]}"; do args+=(--bazel "$label"); done
say "$commit: ${#rows[@]} program(s), ${#labels[@]} label(s)"

archive=$W/bazel/$commit/artifacts.tar.gz
if [ ! -s "$archive" ]; then
	log=$W/logs/bazel-$commit.log
	"$runner" --owner "${SF_OWNER:-sami}" --project "${SF_PROJECT:-infra}" --ref "$commit" \
		--deadline "${SF_BAZEL_DEADLINE:-43200}" --work-disk "${SF_BAZEL_DISK:-64Gi}" \
		--out "$log" --tail 40 --test-arg -test.v "${args[@]}"
	say "the Bazel Job exited $?"
	object=$(sed -nE 's#.*--bazel: stored (gs://[^,]+/artifacts\.tar\.gz),.*#\1#p' "$log" | tail -n 1)
	[ -n "$object" ] || { say "FATAL: the log names no stored artifacts"; exit 70; }
	gcloud storage cp --no-user-output-enabled "$object" "$archive.part" && mv "$archive.part" "$archive" ||
		{ say "FATAL: cannot take $object"; exit 70; }
fi
tree=$W/bazel/$commit/tree
rm -rf "$tree"
mkdir -p "$tree"
tar -xzf "$archive" -C "$tree" || { say "FATAL: cannot unpack $archive"; exit 70; }

# Each run of a target is <package>/<target>/test.log, or test.log under shard_N_of_M beside it.
incomplete=0
for row in "${rows[@]}"; do
	IFS=$'\t' read -r dir variant row_labels <<<"$row"
	out=$W/inventory/$commit/$(echo "${dir#./}" | tr '/' '_').$variant
	: >"$out.run.jsonl"
	: >"$out.run.from"
	missing=()
	for label in $row_labels; do
		target=${label#//}
		mapfile -t logs < <(find "$tree/ordinary/testlogs/${target/://}" -name test.log 2>/dev/null | sort)
		if ((${#logs[@]} == 0)); then
			missing+=("$label")
			continue
		fi
		for f in "${logs[@]}"; do
			echo "$label	${f#"$tree"/}" >>"$out.run.from"
			go tool test2json -t -p "${dir#./}" <"$f" >>"$out.run.jsonl" || missing+=("$label")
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
