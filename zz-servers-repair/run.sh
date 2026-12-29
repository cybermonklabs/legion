#!/usr/bin/env bash
set -o pipefail
mkdir -p /work/out/servers-repair
runner_dir=$(dirname -- "${BASH_SOURCE[0]}")
python3 "$runner_dir/run.py" 2>&1 | tee /work/out/servers-repair/full.log
