#!/bin/bash
# Runs the models pipeline (models.py at PIPE) on the merge-window model at MODEL, with the README's manifest
# entry added to tests/models/manifest.json. Inputs (environment): PIPE, MODEL, DEPTH, STAGES (space separated).
set -uo pipefail
export DEBIAN_FRONTEND=noninteractive TMPDIR=/scratch/tmp MODELS_JAVA=1 MODELS_TOOLS_DIR=/scratch/tools
mkdir -p "$TMPDIR"
stamp() { date -u +%FT%TZ; }
echo "=== SETUP $(stamp) nproc=$(nproc)"
apt-get update -qq >/dev/null && apt-get install -y -qq --no-install-recommends \
  python3 python3-yaml git curl ca-certificates patch procps >/dev/null || { echo "apt failed"; exit 2; }
mkdir -p /scratch/repo && cd /scratch/repo && git init -q
git fetch -q --depth 1 https://github.com/cybermonklabs/legion.git "$PIPE" "$MODEL" || { echo "fetch failed"; exit 2; }
git checkout -q --detach "$PIPE"
git checkout "$MODEL" -- tests/models/merge-window
python3 - <<'EOF'
import json, re
import os
readme = open('tests/models/merge-window/README.md').read()
entry = json.loads(os.environ.get('ENTRY') or re.findall(r'```json\n(.*?)\n```', readme, re.S)[-1])
manifest = json.load(open('tests/models/manifest.json'))
manifest['models'] = [m for m in manifest['models'] if m['id'] != entry['id']] + [entry]
json.dump(manifest, open('tests/models/manifest.json', 'w'), indent=2)
EOF
python3 tests/models/models.py validate || { echo "validate failed"; exit 2; }
python3 tests/models/models.py list | grep -A12 -E '^merge-window' | head -20
args=()
for s in $STAGES; do args+=(--stage "$s"); done
echo "=== RUN $(stamp) depth=$DEPTH stages=$STAGES"
start=$(date +%s)
python3 tests/models/models.py run merge-window --depth "$DEPTH" "${args[@]}" --summary /scratch/summary.md --report /scratch/report.json
code=$?
echo "=== END exit=$code seconds=$(( $(date +%s) - start )) $(stamp)"
echo "=== SUMMARY"; cat /scratch/summary.md
echo "=== VERDICTS"
python3 - <<'EOF'
import json
for line in open('/scratch/report.json'):
    try:
        e = json.loads(line)
    except ValueError:
        continue
    if e.get('Action') in ('pass', 'fail', 'skip') and e.get('Test'):
        print(e['Action'], e['Test'], e.get('Elapsed', ''))
EOF
echo "=== DONE $(stamp)"
