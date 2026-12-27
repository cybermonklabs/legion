#!/usr/bin/env bash
# A digest with a true result is served; after plant.py the same digest is a miss; its neighbour is not.
set -euo pipefail
here=$(cd -- "$(dirname -- "$0")" && pwd)
scratch=$(mktemp -d)
curl -fsSL -o "$scratch/bazel-remote" \
  https://github.com/buchgr/bazel-remote/releases/download/v2.6.4/bazel-remote-2.6.4-linux-amd64
echo "6a6b64666c2238ec6b49b7b29f5e41e4149de09417a0028897c9bffe40376876  $scratch/bazel-remote" | sha256sum -c --quiet
chmod +x "$scratch/bazel-remote"
"$scratch/bazel-remote" --dir="$scratch/dir" --max_size=1 --storage_mode=zstd \
  --http_address=127.0.0.1:28901 --grpc_address=127.0.0.1:28902 > "$scratch/log" 2>&1 &
daemon=$!
trap 'kill "$daemon"; rm -rf "$scratch"' EXIT
for _ in $(seq 50); do curl -fs http://127.0.0.1:28901/status > /dev/null && break; sleep 0.2; done
blob=$(printf 'true output' | sha256sum | cut -d' ' -f1)
curl -fsS -T - "http://127.0.0.1:28901/cas/$blob" <<< '' > /dev/null 2>&1 || true
printf 'true output' | curl -fsS --data-binary @- -X PUT "http://127.0.0.1:28901/cas/$blob"
python3 - "$blob" > "$scratch/good" <<'PY'
import sys
sized = lambda n, b: bytes([n << 3 | 2, len(b)]) + b
digest = sized(1, sys.argv[1].encode()) + bytes([2 << 3, 11])
sys.stdout.buffer.write(sized(2, sized(1, b"out") + sized(2, digest)))
PY
one=$(printf one | sha256sum | cut -d' ' -f1)
two=$(printf two | sha256sum | cut -d' ' -f1)
get() { curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:28901/ac/$1"; }
for key in "$one" "$two"; do curl -fsS --data-binary @"$scratch/good" -X PUT "http://127.0.0.1:28901/ac/$key"; done
echo "before planting: one $(get "$one"), two $(get "$two") (both must be 200)"
echo "$one" > "$scratch/digests"
python3 "$here/plant.py" 127.0.0.1:28901 "$scratch/digests"
echo "after planting one: one $(get "$one") (must be 404), two $(get "$two") (must be 200)"
