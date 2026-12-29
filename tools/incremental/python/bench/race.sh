#!/usr/bin/env bash
# race.sh: builds both forms as committed and with give_digest.py, and runs race.py and pivot_race.py.
set -euo pipefail
cd "$(dirname "$0")/.."
D=$PWD
export CARGO_TARGET_DIR=$D/target PYO3_PYTHON=/work/tmp/pivot-cut/pivot/.venv/bin/python
build() {
	(cd legion/tools/incremental/engine && nice cargo build -j2 --release --bin incremental-engine 2>&1 | sed -n '$p')
	(cd legion/tools/incremental/python && nice cargo build -j2 --release 2>&1 | sed -n '$p')
	mkdir -p "$1"
	cp target/release/incremental-engine "$1/"
	cp target/release/libincremental_python.so "$1/incremental_python.so"
}
build bin
echo "== the shared part as it is, $(git -C legion rev-parse --short=11 HEAD) $(date -u +%FT%TZ)"
$PYO3_PYTHON tools/race.py bin 10 || true
echo "== the real Pivot, an edit right after it read the project $(date -u +%FT%TZ)"
$PYO3_PYTHON tools/pivot_race.py check 3 || true
python3 tools/give_digest.py legion/tools/incremental/engine/src
build bin-gives
echo "== with the reader's digest $(date -u +%FT%TZ)"
$PYO3_PYTHON tools/race.py bin-gives 10
echo "== done $(date -u +%FT%TZ)"
