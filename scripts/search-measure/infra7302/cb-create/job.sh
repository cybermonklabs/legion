#!/usr/bin/env bash
# The cb-create near-copy replay inside its Job. The runner's checkout is the measurement commit,
# RT_SECOND_ROOT is the search head, RT_INPUTS holds the staged corpus. Exit: measure.py's, or 2
# where the corpus is not the one INFRA-1160 calibrated on.
set -uo pipefail
(($# == 2)) || { printf 'usage: job.sh <head> <measurement-revision>\n' >&2; exit 64; }
head=$1 revision=$2
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd) || exit 2
corpus_sha256=d24b3b34f4f1a5a17eb53e0ce94ad0c9ee9fd1d2a387378ab4a37b736e647684
# Two compiles at a time: the setting under which the counts measurement Job built the api
# package's tests within the same 16Gi.
export TMPDIR=/work/tmp GOFLAGS=-p=2
mkdir -p "$TMPDIR" /work/out || exit 2
corpus=$(mktemp "$TMPDIR/near-copy-corpus.XXXXXXXX") || exit 2
gzip -dc "${RT_INPUTS:?the runner names no inputs}/near-copy-corpus.jsonl.gz" >"$corpus" || exit 2
actual=$(sha256sum "$corpus" | cut -d' ' -f1)
[[ $actual == "$corpus_sha256" ]] || {
	printf 'the corpus decompresses to sha256 %s, not %s\n' "$actual" "$corpus_sha256" >&2
	exit 2
}
DISPATCH_NEARCOPY_CORPUS=$corpus exec python3 "$here/measure.py" near-copy \
	--repo "${RT_SECOND_ROOT:?the runner names no second checkout}" --head "$head" \
	--measurement-revision "$revision" --out /work/out/cb-create-replay
