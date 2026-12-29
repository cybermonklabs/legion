#!/bin/bash
# job.sh: renders this checkout with run.sh and prints what came of it as one archive, also after a failure. The log is the
# way back that needs no right on the bucket; $OUT/keep is the copy that the launcher's --artifacts stores.
G=$(cd "$(dirname "$0")" && pwd); export OUT=${OUT:-/work/out}; K=$OUT/keep
mkdir -p "$K/logs" "$K/changed" "$K/differs" || exit 1
ONLY=render bash "$G/run.sh"; s=$?
echo "$s" > "$K/exit"
cp "$OUT"/logs/* "$K/logs/"; cp "$OUT/summary.txt" "$K/"
[ -e "$OUT/gone.txt" ] && cp "$OUT/gone.txt" "$K/"
find "$OUT/changed" -name '*.sql' -exec cp -t "$K/changed" {} +
find "$OUT/render" -maxdepth 1 -name 'differs.*' -exec cp -t "$K/differs" {} +
A=$(mktemp) && tar -C "$K" -czf "$A" . || exit 1
echo "RENDER-SHA $(sha256sum < "$A" | cut -c1-64)"; echo RENDER-BEGIN; base64 -w 100 "$A"; echo RENDER-END
exit "$s"
