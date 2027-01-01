#!/usr/bin/env bash
# save.sh <name> <server url> <work dir>: the whole data directory of a running server, in parts of $PART, each with its sha256, through rt-store. The list of the parts goes last, so a copy without its list is no copy.
set -euo pipefail; NAME=$1 URL=$2 W=$3; [ ! -d /usr/lib/postgresql/18/bin ] || PATH=/usr/lib/postgresql/18/bin:$PATH; HERE=$(cd "$(dirname "$0")" && pwd); export NAME W STORE=${RT_STORE:?no rt-store}; mkdir -p "$W"; rm -f "$W"/part.* "$W/parts.txt"
pg_basebackup -d "$URL" -D - -Ft -X fetch -c fast --no-password | split -b "${PART:-2G}" -a 4 -d --filter="bash '$HERE/part.sh'" - ''
echo "whole $(wc -l < "$W/parts.txt") $(awk '{n += $3} END {print n}' "$W/parts.txt")" >> "$W/parts.txt"; "$STORE" put "$W/parts.txt" "$NAME/parts.txt" >&2; echo "SAVED $NAME: $(tail -1 "$W/parts.txt")"
