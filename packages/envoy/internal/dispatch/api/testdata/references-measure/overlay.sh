#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -ne 2 ]; then
	echo "usage: $0 <repository root> <overlay JSON to write>" >&2
	exit 2
fi
root=$(cd "$1" && pwd -P)
here=$(cd "$(dirname "$0")" && pwd -P)
heads="$root/packages/envoy/internal/dispatch/refs/heads.go"
names="$root/packages/envoy/internal/dispatch/api/references_measure_names_test.go"
# A changed heads.go needs a new payload, or the overlay would discard that change.
want=86cf662142b60149a507844d46e354a33cbfab56500dd7578b76d42ba29295e9
have=$(sha256sum "$heads" | cut -d' ' -f1)
if [ "$have" != "$want" ]; then
	echo "$heads has sha256 $have, not $want, the text refs_heads.go.txt replaces; make refs_heads.go.txt from it again" >&2
	exit 1
fi
if [ -e "$names" ]; then
	echo "$names exists in the checkout; the overlay adds that file, so remove the checkout's copy" >&2
	exit 1
fi
jq -n --arg heads "$heads" --arg headsBy "$here/refs_heads.go.txt" --arg names "$names" --arg namesBy "$here/api_references_measure_names_test.go.txt" \
	'{Replace: {($heads): $headsBy, ($names): $namesBy}}' >"$2"
