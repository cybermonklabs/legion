#!/usr/bin/env bash
# run-mode-switch.sh <HEAD> <results dir>
# c-mode-switch at HEAD in four build Jobs in parallel: the candidate and the controls ctlA, ctlB and ctlC
# (job-mode-switch.sh). Results: <results dir>/mode-switch-<arm>.* and the unpacked artifacts in
# <results dir>/mode-switch-<arm>/.
set -euo pipefail
. "$(dirname "$0")/lib.sh"
HEAD=${1:-}
require_head "$HEAD"
res=${2:?give a results directory}
arms=(candidate ctlA ctlB ctlC)
for arm in "${arms[@]}"; do
  submit_job "$HEAD" "mode-switch-$arm" "$res" "bash /work/tmp/drivers/job-mode-switch.sh $arm" --mem 12Gi --deadline 5400 &
done
wait
for arm in "${arms[@]}"; do
  name=mode-switch-$arm
  if [ -f "$res/$name.artifacts.tar.gz" ]; then
    mkdir -p "$res/$name"
    tar -xzf "$res/$name.artifacts.tar.gz" -C "$res/$name"
  fi
  printf '%-22s legion-remote-test exit %s  artifacts %s\n' "$name" "$(cat "$res/$name.exit")" \
    "$(cat "$res/$name.artifacts-url" 2>/dev/null || echo none)"
done
python3 -I - "$res" "${arms[@]}" <<'EOF'
import glob, json, os, sys
res, arms = sys.argv[1], sys.argv[2:]
for arm in arms:
    found = glob.glob(os.path.join(res, "mode-switch-" + arm, "**", "reading.json"), recursive=True)
    if not found:
        print(f"{arm:10} no reading.json")
        continue
    reading = json.load(open(found[0]))
    print(f"{arm:10} complete={reading.get('complete')} failed={reading.get('failed')} reading={json.dumps(reading.get('reading'), sort_keys=True)}")
EOF
