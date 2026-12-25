#!/usr/bin/env bash
set -uo pipefail
prefix=${RECALL_EXPORT_PREFIX:?RECALL_EXPORT_PREFIX must name the private export storage prefix}
fail() {
	printf 'store-export.sh: %s\n' "$1" >&2
	exit 2
}
usage() {
	printf '%s\n' 'store-export.sh put <export file>' 'store-export.sh get <generation> <sha256> <output file>' >&2
	exit 64
}

case ${1:-} in
put)
	(($# == 2)) || usage
	file=$2
	[[ -f $file && -r $file ]] || fail "cannot read $file"
	bytes=$(stat -c %s "$file")
	sha256=$(sha256sum "$file" | cut -d' ' -f1)
	url=$prefix/$sha256-recall.jsonl
	printf 'export %s: %s bytes, sha256 %s\n' "$file" "$bytes" "$sha256"
	gcloud storage cp --if-generation-match=0 "$file" "$url" ||
		printf 'gcloud storage cp did not write %s; reading the object already there\n' "$url" >&2
	generation=$(gcloud storage objects describe "$url" --format='value(generation)') || fail "no object $url"
	[[ $generation =~ ^[1-9][0-9]*$ ]] || fail "$url answers generation '$generation'"
	read -r stored_bytes stored_sha256 < <(gcloud storage cat "$url#$generation" | python3 -c '
import hashlib, sys
digest, size = hashlib.sha256(), 0
for block in iter(lambda: sys.stdin.buffer.read(1 << 20), b""):
    digest.update(block)
    size += len(block)
print(size, digest.hexdigest())
')
	[[ $stored_bytes == "$bytes" && $stored_sha256 == "$sha256" ]] ||
		fail "$url#$generation holds $stored_bytes bytes with sha256 $stored_sha256, not $bytes bytes with sha256 $sha256"
	printf 'stored %s#%s: read back %s bytes, sha256 %s\n' "$url" "$generation" "$stored_bytes" "$stored_sha256"
	;;
get)
	(($# == 4)) || usage
	generation=$2 sha256=$3 file=$4
	[[ $generation =~ ^[1-9][0-9]*$ && $sha256 =~ ^[0-9a-f]{64}$ ]] || usage
	[[ ! -e $file ]] || fail "$file exists"
	url=$prefix/$sha256-recall.jsonl
	(umask 077 && gcloud storage cat "$url#$generation" >"$file.part") ||
		{ rm -f -- "$file.part"; fail "gcloud storage cat $url#$generation failed"; }
	read_sha256=$(sha256sum "$file.part" | cut -d' ' -f1)
	[[ $read_sha256 == "$sha256" ]] || { rm -f -- "$file.part"; fail "$url#$generation holds sha256 $read_sha256, not $sha256"; }
	mv -- "$file.part" "$file" || fail "cannot move the export to $file"
	printf 'read %s#%s into %s: %s bytes, sha256 %s\n' "$url" "$generation" "$file" "$(stat -c %s "$file")" "$read_sha256"
	;;
*) usage ;;
esac
