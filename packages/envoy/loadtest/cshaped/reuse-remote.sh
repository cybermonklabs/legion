#!/usr/bin/env bash
set -uo pipefail
out=${1:?usage: reuse-remote.sh <out dir> <bucket> <object> <generation> <sha256>}
bucket=${2:?} object=${3:?} generation=${4:?} want=${5:?}
say() { printf 'REUSE %s %s\n' "$(date -u +%FT%TZ)" "$*"; }
fail() { say "FAILED $*"; exit 1; }
[[ $generation =~ ^[1-9][0-9]*$ && $want =~ ^[0-9a-f]{64}$ ]] || fail 'invalid generation or SHA-256'
mkdir -p "$out" || fail "make $out"
work=$(mktemp -d "${TMPDIR:-/tmp}/reuse.XXXXXX") || fail 'make work directory'
producer=''
cleanup() {
  if [[ -n $producer ]]; then kill "$producer" 2>/dev/null || :; wait "$producer" 2>/dev/null || :; fi
}
trap cleanup EXIT
say "start commit=$(git rev-parse HEAD) work=$work"
archive=$work/evidence.tar.gz
encoded=$(jq -rn --arg s "$object" '$s | @uri') || fail 'encode object name'
token() {
  curl -fsS -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | jq -er .access_token
}
tok=$(token) || fail 'pod access token'
curl -fsS --retry 5 --retry-all-errors -H @/dev/fd/3 -o "$out/input-metadata.json" \
  "https://storage.googleapis.com/storage/v1/b/$bucket/o/$encoded?generation=$generation" 3<<< "Authorization: Bearer $tok" || fail 'archive metadata'
jq -e --arg bucket "$bucket" --arg object "$object" --arg generation "$generation" \
  '.bucket == $bucket and .name == $object and .generation == $generation' "$out/input-metadata.json" >/dev/null || fail 'archive generation identity'
tok=$(token) || fail 'pod access token'
curl -fsS --retry 5 --retry-all-errors -H @/dev/fd/3 -o "$archive" \
  "https://storage.googleapis.com/storage/v1/b/$bucket/o/$encoded?alt=media&generation=$generation" 3<<< "Authorization: Bearer $tok" || fail 'archive download'
unset tok
got=$(sha256sum "$archive" | cut -d' ' -f1) || fail 'archive SHA-256'
[[ $got == "$want" ]] || fail "archive SHA-256 $got, want $want"
[[ $(stat -c %s "$archive") == $(jq -r .size "$out/input-metadata.json") ]] || fail 'archive size'
say "verified gs://$bucket/$object generation=$generation bytes=$(stat -c %s "$archive") sha256=$got"
mkdir -p "$work/job" || fail 'make input directory'
tar -xzf "$archive" -C "$work/job" plan.json live-reads.jsonl attribution-boundaries.log attribution.out attribution.json || fail 'small inputs or archive integrity'
say 'unpacked small inputs; archive decompressed to its checked end'
(cd packages/envoy && go build -p 2 -o "$work/loadgen" ./loadtest) || fail 'build loadgen'
say 'built loadgen'
mkfifo "$work/pg.log" "$work/pg-b.log" || fail 'make raw-log streams'
(
  tar -xzOf "$archive" pg.log >"$work/pg.log"
  first=$?
  printf 'pg.log exit=%d\n' "$first" >"$out/streams.txt"
  tar -xzOf "$archive" pg-b.log >"$work/pg-b.log"
  second=$?
  printf 'pg-b.log exit=%d\n' "$second" >>"$out/streams.txt"
  [[ $first == 0 && $second == 0 ]]
) &
producer=$!
"$work/loadgen" cshaped-attribution -plan "$work/job/plan.json" -reads "$work/job/live-reads.jsonl" \
  -statements packages/envoy/loadtest/cshaped/attribution-statements.txt \
  -pg-log "$work/pg.log" -pg-log "$work/pg-b.log" \
  -p1-head live -p1-base base_a -p2-head head_b -p2-base live_b -boundaries "$work/job/attribution-boundaries.log" \
  -out "$out/attribution.json" -reads-table "$out/attribution-reads.tsv" -reuse-prefix "$out/reuse" >"$out/attribution.out"
judge=$?
if [[ $judge != 0 ]]; then fail "analysis exit=$judge"; fi
wait "$producer"
stream=$?
producer=''
[[ $stream == 0 ]] || fail "raw-log producer exit=$stream"
[[ $(wc -l <"$out/streams.txt") == 2 ]] || fail 'missing stream completion records'
say 'parsed both complete raw-log streams'
python3 - "$work/job" "$out" <<'PY'
import pathlib
import sys
original, out = map(pathlib.Path, sys.argv[1:])
def comparable(path):
    return b''.join(line for line in path.read_bytes().splitlines(keepends=True) if not line.startswith(b'ATTRIBUTION-WRITTEN '))
if comparable(original / 'attribution.out') != comparable(out / 'attribution.out'):
    raise SystemExit('original printout differs outside ATTRIBUTION-WRITTEN')
if (original / 'attribution.json').read_bytes() != (out / 'attribution.json').read_bytes():
    raise SystemExit('original JSON differs')
print('SAME original printout except ATTRIBUTION-WRITTEN; original JSON byte-identical')
PY
[[ $? == 0 ]] || fail 'original output equality'
python3 packages/envoy/loadtest/cshaped/reuse-summary.py "$out/reuse" "$out" || fail 'reuse summary'
gzip -6 "$out/reuse-events.tsv" || fail 'compress row events'
sha256sum "$out"/* || fail 'output hashes'
say 'done; diagnostic only, no new judge decision'
