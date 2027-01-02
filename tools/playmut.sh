#!/bin/bash
# playmut.sh <checkout> <patch relative to packages/envoy>...: the named test must fail with the fault. It must pass without it: run it first
C=$1; shift; O=$(mktemp -d)
for p in "$@"; do
  P=$C/packages/envoy/$p; pkg=$(sed -n 's/^# package: //p' "$P"); t=$(sed -n 's/^# must fail: //p' "$P" | cut -d/ -f1 | sort -u | paste -sd"|")
  d=$O/$(basename "$p" .patch); mkdir -p "$d"; j='{"Replace":{'; s=
  for f in $(sed -n 's#^+++ b/##p' "$P"); do mkdir -p "$d/$(dirname "$f")"; cp "$C/$f" "$d/$f"; j="$j$s\"$C/$f\":\"$d/$f\""; s=,; done
  echo "$j}}" > "$d/o.json"; (cd "$d" && patch -s -p1 < "$P") || { echo "NO FIT $p"; continue; }
  cd "$C/packages/envoy"; case $pkg in ./infra/*) cd infra; pkg=./${pkg#./infra/};; esac
  out=$(GOFLAGS="-overlay=$d/o.json" /legion/scratch/tmp/i7055/tools/t.sh -timeout 8m -run "^$t\$" "$pkg" 2>&1)
  if grep -qE -- "^--- FAIL: ($t) " <<<"$out"; then echo "CAUGHT $(basename "$p"): $(grep -E 'Messages:|Error: ' <<<"$out" | head -2 | tr -s ' \t\n' ' ' | cut -c1-260)"; else echo "NOT CAUGHT $(basename "$p"): $(tail -3 <<<"$out" | cut -c1-200)"; fi
done
