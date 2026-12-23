#!/usr/bin/env bash
# pertext-remote.sh <out dir> <bucket> <object> <generation> <sha256>: an attribution Job's judgement
# again, with the per-text split, from the Job's own evidence archive (a diagnostic, not a reading).
# It fetches the archive at that generation with the pod's own account and refuses it unless its
# sha256 is the one given, builds loadgen from this checkout and judges the archive's two Postgres
# logs read straight out of the archive, so neither is unpacked. The judge's printout and JSON are
# then compared with the Job's own, which the archive holds; the split, the table, the printout and
# that comparison go to <out dir>.
set -uo pipefail
out=${1:?usage: pertext-remote.sh <out dir> <bucket> <object> <generation> <sha256>}
bucket=${2:?} object=${3:?} generation=${4:?} want=${5:?}
say() { echo "PERTEXT $(date -u +%FT%TZ) $*"; }
fail() {
  say "FAILED $*"
  exit 1
}
mkdir -p "$out" || fail "make $out"
work=$(mktemp -d "${TMPDIR:-/tmp}/pertext.XXXXXX") || fail "make a work directory"
say "start $(git rev-parse HEAD) work=$work disk=[$(df -h "$work" | tail -n1)] nproc=$(nproc)"
archive=$work/evidence.tar.gz
tok=$(curl -fsS -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | jq -r .access_token) ||
  fail "the pod's access token"
curl -fsS --retry 5 --retry-all-errors -H @/dev/fd/3 -o "$archive" \
  "https://storage.googleapis.com/storage/v1/b/$bucket/o/$(jq -rn --arg s "$object" '$s | @uri')?alt=media&generation=$generation" 3<<< "Authorization: Bearer $tok" ||
  fail "fetch gs://$bucket/$object generation=$generation"
got=$(sha256sum "$archive" | cut -d' ' -f1)
[ "$got" = "$want" ] || fail "gs://$bucket/$object generation=$generation: sha256 $got, want $want"
say "fetched gs://$bucket/$object generation=$generation bytes=$(stat -c %s "$archive") sha256=$got"
mkdir -p "$work/job" && tar -xzf "$archive" -C "$work/job" plan.json live-reads.jsonl attribution-boundaries.log attribution.out attribution.json ||
  fail "unpack the plan, the reads, the boundaries and the Job's own judgement"
say "unpacked $(ls "$work/job" | tr '\n' ' ')"
(cd packages/envoy && go build -o "$work/loadgen" ./loadtest) || fail "build loadgen"
say "built loadgen"
"$work/loadgen" cshaped-attribution -plan "$work/job/plan.json" -reads "$work/job/live-reads.jsonl" \
  -statements packages/envoy/loadtest/cshaped/attribution-statements.txt \
  -pg-log <(tar -xzOf "$archive" pg.log) -pg-log <(tar -xzOf "$archive" pg-b.log) \
  -p1-head live -p1-base base_a -p2-head head_b -p2-base live_b -boundaries "$work/job/attribution-boundaries.log" \
  -out "$out/attribution.json" -reads-table "$out/attribution-reads.tsv" -per-text "$out/attribution-texts.tsv" > "$out/attribution.out" ||
  fail "the judgement"
say "judged: $(wc -l < "$out/attribution-texts.tsv") split lines, $(wc -l < "$out/attribution-reads.tsv") table lines"
# The Job's printout names its own paths on its ATTRIBUTION-WRITTEN line, so that line is left out.
if diff <(grep -v '^ATTRIBUTION-WRITTEN ' "$work/job/attribution.out") <(grep -v '^ATTRIBUTION-WRITTEN ' "$out/attribution.out") > "$out/printout.diff" &&
  cmp -s "$work/job/attribution.json" "$out/attribution.json"; then
  say "SAME the printout (but its ATTRIBUTION-WRITTEN line) and the JSON equal the Job's own"
else
  say "DIFFERENT from the Job's own: printout.diff $(wc -l < "$out/printout.diff") lines, JSON cmp $(cmp "$work/job/attribution.json" "$out/attribution.json" 2>&1 | head -n1)"
  exit 2
fi
gzip -9 "$out/attribution-texts.tsv"
sha256sum "$out"/* | sed 's/^/PERTEXT sha256 /'
say "done"
