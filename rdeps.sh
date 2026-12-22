#!/usr/bin/env bash
# Run by legion-remote-test.sh --sh at a head: which of INFRA-7125's v16 labels a set of changed
# files reaches (bazel query rdeps), with a positive control file each label is known to hold.
# The caller prepends CHANGED='<space-separated repository paths>' and LABELS='<labels>'.
set -uo pipefail
out=/work/results
mkdir -p "$out"
labels=$(printf '%s + ' $LABELS)
labels=${labels% + }
q() { bazel query --keep_going --noshow_progress "$1" 2>"$out/query.err"; }
: >"$out/reach.txt"
for f in $CHANGED ciphertoken-positive-control; do
  if [ "$f" = ciphertoken-positive-control ]; then
    path=packages/envoy/internal/ciphertoken/brokertoken.go
    tag=positive-control
  else
    path=$f
    tag=changed
  fi
  if [ ! -e "$path" ]; then
    printf '%s %s: deleted at the head\n' "$tag" "$path" | tee -a "$out/reach.txt"
    continue
  fi
  label=$(q "$path" | head -1)
  if [ -z "$label" ]; then
    printf '%s %s: no Bazel target holds it (%s)\n' "$tag" "$path" "$(tail -1 "$out/query.err")" | tee -a "$out/reach.txt"
    continue
  fi
  hits=$(q "set($labels) intersect rdeps(set($labels), $label)" | tr '\n' ' ')
  printf '%s %s (%s): %s\n' "$tag" "$path" "$label" "${hits:-no v16 label}" | tee -a "$out/reach.txt"
done
grep -q '^positive-control .*ciphertoken_test' "$out/reach.txt" || { echo 'positive control did not reach ciphertoken_test' >&2; exit 1; }
