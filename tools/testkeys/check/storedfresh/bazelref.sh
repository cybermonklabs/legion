#!/usr/bin/env bash
# The executed reference of c-stored-equals-fresh, from the repository's own test targets.
#
#   tools/testkeys/check/storedfresh/bazelref.sh <run ref> <commit> <labels.tsv> <workdir>
#
# The document's general rule says the expected tests of a Go target are the names its -test.list
# gives and "the subtests that an unchanged, uncached full run reports, mapped to the arguments,
# tags and shards of the target". In this repository no `--script` or `--go` build Job can make such
# a run for a program that needs a service: the runner starts PostgreSQL and NATS only for a
# manifest-backed Job, and `.github/ci-images.yaml` exists at no commit, so those pods have neither.
# The repository's own way of running these tests is Bazel, whose rules bring each target's
# services, so the executed reference comes from `bazel test` through the build service.
#
# labels.tsv has one row per program and variant:
#
#   <./package dir>	<variant>	<label>[ <label>...]
#
# A program split into parts (go_test_part, CONTAINER_PARTS) names every part on its row: the names
# of the program are the union of what its parts report, and a part left out would be a name with no
# evidence.
#
# This script runs on the box that reaches the build service, not inside a Job. It makes one Bazel
# Job for the commit with every label of the file, takes the stored artifacts, and writes, for each
# program, inventory/<commit>/<slug>.<variant>.run.jsonl in the shape run.sh writes it, so
# compare.py reads both the same way.
set -uo pipefail

ref=${1:?usage: bazelref.sh <run ref> <commit> <labels.tsv> <workdir>}
commit=${2:?usage: bazelref.sh <run ref> <commit> <labels.tsv> <workdir>}
labels_file=${3:?usage: bazelref.sh <run ref> <commit> <labels.tsv> <workdir>}
W=${4:?usage: bazelref.sh <run ref> <commit> <labels.tsv> <workdir>}

runner=${SF_RUNNER:-/opt/legion-remote-test/legion-remote-test.sh}
mkdir -p "$W/inventory/$commit" "$W/logs" "$W/bazel/$commit" || exit 70
say() { printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*"; }

mapfile -t rows < <(grep -v '^#' "$labels_file" | grep -v '^$')
((${#rows[@]})) || { say "FATAL: $labels_file names no label"; exit 70; }

args=()
for row in "${rows[@]}"; do
	IFS=$'\t' read -r _dir _variant labels <<<"$row"
	for label in $labels; do
		args+=(--bazel "$label")
	done
done
say "$commit: ${#rows[@]} program(s), ${#args[@]} label argument(s)"

# One Bazel Job for the commit. The runner passes --nocache_test_results itself, so every target
# runs; -test.v makes each test binary report the name of every test and subtest it runs.
log=$W/logs/bazel-$commit.log
if [ ! -s "$W/bazel/$commit/artifacts.tar.gz" ]; then
	"$runner" --owner "${SF_OWNER:-sami}" --project "${SF_PROJECT:-infra}" --ref "$ref" \
		--deadline "${SF_BAZEL_DEADLINE:-43200}" --out "$log" --tail 40 \
		--test-arg -test.v "${args[@]}"
	say "the Bazel Job exited $?"
	run=$(sed -nE 's/.*run ([0-9TZ]+-[0-9a-f]+-[0-9a-f]+).*/\1/p' "$log" | tail -n 1)
	[ -n "$run" ] || { say "FATAL: the log names no run id, so there are no artifacts to take"; exit 70; }
	say "run $run; taking gs://theorem-build-io/out/legion/$run/artifacts.tar.gz"
	gcloud storage cp --no-user-output-enabled \
		"gs://theorem-build-io/out/legion/$run/artifacts.tar.gz" "$W/bazel/$commit/artifacts.tar.gz" ||
		{ say "FATAL: cannot take the artifacts of run $run"; exit 70; }
fi
rm -rf "$W/bazel/$commit/tree"
mkdir -p "$W/bazel/$commit/tree"
tar xzf "$W/bazel/$commit/artifacts.tar.gz" -C "$W/bazel/$commit/tree" || { say "FATAL: cannot unpack the artifacts"; exit 70; }

# Every test.log the leg holds, by the label it belongs to. Bazel writes
# bazel-testlogs/<package path>/<target>/test.log, and a sharded or flaky target writes
# shard_N_of_M/test.log and attempt_N.log beside it: every one of them is a run of that target, and
# the names of the target are the union over all of them.
mapfile -t logs < <(find "$W/bazel/$commit/tree" -name 'test.log' -o -name 'test_attempt_*.log' | sort)
if ((${#logs[@]} == 0)); then
	say "FATAL: the artifacts hold no test.log, so this run enumerated nothing. The tree holds:"
	find "$W/bazel/$commit/tree" -maxdepth 3 | head -n 40
	exit 70
fi
say "${#logs[@]} test log(s) in the leg"

for row in "${rows[@]}"; do
	IFS=$'\t' read -r dir variant labels <<<"$row"
	slug=$(echo "${dir#./}" | tr '/' '_')
	out=$W/inventory/$commit/$slug.$variant
	: >"$out.run.jsonl"
	: >"$out.run.from"
	found=0
	for label in $labels; do
		pkg=${label%%:*}
		pkg=${pkg#//}
		target=${label##*:}
		while IFS= read -r f; do
			found=$((found + 1))
			printf '%s\n' "$f" >>"$out.run.from"
			go tool test2json -t -p "${dir#./}" <"$f" >>"$out.run.jsonl"
		done < <(printf '%s\n' "${logs[@]}" | grep -F "/$pkg/$target/" || true)
	done
	if ((found == 0)); then
		say "NO EVIDENCE: $dir $variant: the leg holds no test log for $labels"
		echo 1 >"$out.run.status"
	else
		echo 0 >"$out.run.status"
		echo "$commit" >"$out.runfrom"
	fi
done
say "$commit: wrote the executed reference of ${#rows[@]} program(s) under $W/inventory/$commit"
