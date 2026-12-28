#!/usr/bin/env bash
# pod.sh [--synthetic copies|crowded|refused] HEAD REPO: cb-create's near-copy replay at HEAD, a commit that REPO holds, in the issue pod.
# The corpus is the text of real issues (export-corpus.sh), so the run stays in this pod: the corpus, a PostgreSQL of the run's own, the
# build and every log are in one new directory of mode 700 under $TMPDIR. At the end only its out directory is left, which holds
# summary.txt, result.json, manifest.json and the logs.
# No line of the run holds a title or a body, only keys, scores and counts.
#   --synthetic  invented issues in place of the corpus (synthetic-corpus.py): copies must pass, crowded must fail its false refusals
#                and refused must fail at a create. Each word of theirs holds a marker, and the run exits 3 where a file of the out
#                directory, or what measure.py prints, holds it
# The build takes POD_LOCK, the lock that the pod's heavy commands share. Exit: measure.py's, or 2 where the run could not start.
set -uo pipefail
umask 077
usage() { sed -n '2,11p' "$0" >&2; exit 64; }
synthetic=""
if [[ ${1:-} == --synthetic ]]; then
	synthetic=${2:-}
	[[ $synthetic =~ ^(copies|crowded|refused)$ ]] || usage
	shift 2
fi
[[ $# == 2 && $1 =~ ^[0-9a-f]{40}$ ]] || usage
head=$1 repo=$2
here=$(dirname "$(realpath "${BASH_SOURCE[0]}")")
revision=$(git -C "$here" rev-parse HEAD) || exit 2
dir=$(mktemp -d "${TMPDIR:?the pod names its scratch directory}/near-copy-replay.XXXXXX") || exit 2
mkdir "$dir/work" "$dir/corpus" || exit 2
export LEGION_TESTPG_DIR=$dir/pg LEGION_TESTPG_LOG=$dir/pg/server.log TMPDIR=$dir/work
finish() {
	[[ ! -f $dir/pg/data/postmaster.pid ]] || legion-testpg stop >/dev/null || printf 'pod.sh: the server in %s did not stop\n' "$dir/pg" >&2
	rm -rf -- "$dir/pg" "$dir/work" "$dir/corpus"
}
trap finish EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])') || exit 2
export LEGION_TEST_PG_DSN=postgres://replay@127.0.0.1:$port/replay
if [[ -n $synthetic ]]; then
	python3 -B "$here/synthetic-corpus.py" "$synthetic" >"$dir/corpus/corpus.jsonl" || exit 2
else
	bash "$here/export-corpus.sh" "$dir/corpus" || exit 2
fi
legion-testpg ensure || exit 2
DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN DISPATCH_NEARCOPY_CORPUS=$dir/corpus/corpus.jsonl \
	NEAR_COPY_BUILD_LOCK=${POD_LOCK:-/legion/scratch/tmp/pod.lock} GOWORK=off GOFLAGS=-p=2 \
	python3 -B "$here/measure.py" near-copy --repo "$repo" --head "$head" --measurement-revision "$revision" --out "$dir/out" 2>&1 | tee "$dir/printed.log"
rc=${PIPESTATUS[0]}
mv -- "$dir/printed.log" "$dir/out/" || exit 2
if [[ -n $synthetic ]]; then
	marker=$(python3 -c 'import re, sys; print(re.search(r"^MARKER = \"(\w+)\"$", open(sys.argv[1]).read(), re.M)[1])' "$here/synthetic-corpus.py") || exit 2
	printf 'marker %s: on %s of %s lines of the corpus; output files searched: %s\n' "$marker" \
		"$(grep -ci -- "$marker" "$dir/corpus/corpus.jsonl")" "$(wc -l <"$dir/corpus/corpus.jsonl")" "$(find "$dir/out" -type f | wc -l)"
	if find "$dir/out" -type f -exec zgrep -ilF -- "$marker" {} + | grep .; then
		printf 'the files above hold text of an issue\n'
		exit 3
	fi
	printf 'no output file holds the marker\n'
fi
exit "$rc"
