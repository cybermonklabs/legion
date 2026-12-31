#!/usr/bin/env bash
# part.sh: one part of save.sh, from standard input; split gives FILE, save.sh gives W, STORE and NAME
set -euo pipefail; p=$W/part.$FILE t0=$SECONDS; cat > "$p"; s=$(sha256sum < "$p" | cut -c1-64); n=$(stat -c %s "$p")
for i in 1 2 3; do "$STORE" put "$p" "$NAME/part.$FILE" >&2 && break; [ $i != 3 ] || exit 1; sleep 5; done; echo "part.$FILE $s $n" >> "$W/parts.txt"; rm -f "$p"; echo "SAVED part.$FILE $n bytes in $((SECONDS - t0)) s" >&2
