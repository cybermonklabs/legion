#!/usr/bin/env bash
# people-cut2-ref.sh: the broker reference as //docs/site:broker_reference makes it, with the generator's own words
set -uo pipefail
o=$(mktemp -d); go -C packages/envoy run ./cmd/cipher-refgen "$PWD" "$o/out" >/tmp/ref.log 2>&1; echo "CUT2_REF_EXIT $?"; grep -v downloading /tmp/ref.log | cut -c1-1500 | head -20; ls "$o/out" 2>/dev/null | head
