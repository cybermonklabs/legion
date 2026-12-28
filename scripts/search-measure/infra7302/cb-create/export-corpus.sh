#!/usr/bin/env bash
# export-corpus.sh DIR: reads dispatch://INFRA-1160's near-copy corpus (near-copy-corpus.jsonl.gz, version 1) from Dispatch into
# DIR/corpus.jsonl and checks it against the artifact's record. The corpus is the text of real issues, so DIR must be a directory that
# only its owner can open, and the file goes nowhere else.
set -uo pipefail
umask 077
(($# == 1)) || { sed -n '2,4p' "$0" >&2; exit 64; }
dir=$1
bytes=20075070
sha256=dfd88c1f518f663bbd7c74bbb6ae1a1f15556498233e2c9a59523ef28a40d85b
jsonl_sha256=d24b3b34f4f1a5a17eb53e0ce94ad0c9ee9fd1d2a387378ab4a37b736e647684
fail() {
	printf 'export-corpus.sh: %s\n' "$1" >&2
	exit 2
}
[[ -d $dir && $(stat -c %a "$dir") == 700 ]] || fail "$dir is no directory of mode 700"
packed=$dir/corpus.jsonl.gz
trap 'rm -f -- "$packed"' EXIT
dispatch api --path /api/v1/issues/INFRA-1160/artifacts/near-copy-corpus-jsonl-gz/versions/1 >"$packed" ||
	fail 'reading the corpus from Dispatch failed'
read_bytes=$(stat -c %s "$packed")
read_sha256=$(sha256sum "$packed" | cut -d' ' -f1)
[[ $read_bytes == "$bytes" && $read_sha256 == "$sha256" ]] ||
	fail "Dispatch served $read_bytes bytes with sha256 $read_sha256, not INFRA-1160's $bytes bytes with sha256 $sha256"
gzip -dc "$packed" >"$dir/corpus.jsonl" || fail 'the corpus does not decompress'
read_jsonl=$(sha256sum "$dir/corpus.jsonl" | cut -d' ' -f1)
[[ $read_jsonl == "$jsonl_sha256" ]] || fail "the corpus decompresses to sha256 $read_jsonl, not $jsonl_sha256"
printf 'read INFRA-1160 near-copy-corpus.jsonl.gz v1: %s bytes, sha256 %s; decompressed sha256 %s\n' "$bytes" "$sha256" "$jsonl_sha256"
