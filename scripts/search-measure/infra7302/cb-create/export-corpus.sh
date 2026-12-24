#!/usr/bin/env bash
# Stages dispatch://INFRA-1160's near-copy corpus (near-copy-corpus.jsonl.gz, version 1) for the
# cb-create replay Job: reads it from Dispatch, checks it against the artifact's record, writes it
# create-only under gs://theorem-build-io/in/, reads it back by generation and prints the runner's
# --input pin. With --dry-run it reads and checks the corpus and uploads nothing.
set -uo pipefail
bytes=20075070
sha256=dfd88c1f518f663bbd7c74bbb6ae1a1f15556498233e2c9a59523ef28a40d85b
jsonl_sha256=d24b3b34f4f1a5a17eb53e0ce94ad0c9ee9fd1d2a387378ab4a37b736e647684
object=infra/infra7302/cb-create/$sha256-near-copy-corpus.jsonl.gz
url=gs://theorem-build-io/in/$object
dry=0
case "${1:-}" in
--dry-run) dry=1 ;;
"") ;;
*)
	printf 'usage: %s [--dry-run]\n' "$0" >&2
	exit 64
	;;
esac
fail() {
	printf '%s\n' "$1" >&2
	exit 2
}
work=$(mktemp -d) || exit 2
trap 'rm -rf -- "$work"' EXIT
file=$work/near-copy-corpus.jsonl.gz
(umask 077 && dispatch api --path /api/v1/issues/INFRA-1160/artifacts/near-copy-corpus-jsonl-gz/versions/1 >"$file") ||
	fail 'reading the corpus from Dispatch failed'
read_bytes=$(stat -c %s "$file")
read_sha256=$(sha256sum "$file" | cut -d' ' -f1)
[[ $read_bytes == "$bytes" && $read_sha256 == "$sha256" ]] ||
	fail "Dispatch served $read_bytes bytes with sha256 $read_sha256, not INFRA-1160's $bytes bytes with sha256 $sha256"
read_jsonl=$(gzip -dc "$file" | sha256sum | cut -d' ' -f1)
[[ $read_jsonl == "$jsonl_sha256" ]] || fail "the corpus decompresses to sha256 $read_jsonl, not $jsonl_sha256"
printf 'read INFRA-1160 near-copy-corpus.jsonl.gz v1: %s bytes, sha256 %s; decompressed sha256 %s\n' "$bytes" "$sha256" "$jsonl_sha256"
if ((dry)); then
	printf 'dry run: would write %s with gcloud storage cp --if-generation-match=0\n' "$url"
	exit 0
fi
# A second run finds the object already written; it reads that one back instead of replacing it.
gcloud storage cp --if-generation-match=0 "$file" "$url" ||
	printf 'gcloud storage cp did not write %s; reading the object already there\n' "$url" >&2
generation=$(gcloud storage objects describe "$url" --format='value(generation)') || fail "no object $url"
[[ $generation =~ ^[1-9][0-9]*$ ]] || fail "$url answers generation '$generation'"
stored_sha256=$(gcloud storage cat "$url#$generation" | sha256sum | cut -d' ' -f1)
[[ $stored_sha256 == "$sha256" ]] || fail "$url#$generation holds sha256 $stored_sha256, not $sha256"
printf 'stored %s#%s, sha256 %s\n' "$url" "$generation" "$sha256"
printf 'CORPUS_GENERATION=%s\n' "$generation"
printf -- '--input near-copy-corpus.jsonl.gz=%s#%s@%s\n' "$object" "$generation" "$sha256"
