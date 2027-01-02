#!/bin/bash
cd "$1" || exit 2
n=0; bad=0
while read -r p; do
  n=$((n+1))
  if ! out=$(patch --dry-run -p1 -f < "$p" 2>&1); then bad=$((bad+1)); echo "FAILS $p"; fi
done < <(find packages/envoy -path '*/testdata/*' -name '*.patch' -not -path '*/node_modules/*')
echo "$1: $n patches, $bad fail"
