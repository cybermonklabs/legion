#!/usr/bin/env bash
# page.sh <new text of our line after "first part of #12926: ">: replaces our line's text on the lanes page, again where another edit came between.
W=$(cat /legion/scratch/tmp/infra9586-tester-current); L=$W/lane
for _ in 1 2 3 4 5 6; do dispatch doc-read --issue INFRA-6722 --artifact ci-lanes-md 2>/dev/null > $L/lanes.md; ops=$(python3 - "$L/lanes.md" "$1" <<'PY'
import json,sys
l=[x for x in open(sys.argv[1]) if '#15475 (INFRA-9586)' in x]; assert len(l)==1,l
old=l[0].strip().split('first part of #12926: ',1)[1]; print(json.dumps([{'op':'replace','find':old,'with':sys.argv[2],'occurrence':0}]))
PY
); T=$(sed -n 's/^Document token: //p' $L/lanes.md); R=$(timeout 20 dispatch doc-edit --issue INFRA-6722 --artifact ci-lanes-md --ops-json "$ops" --precondition-json "{\"document\":\"$T\"}" 2>&1 | head -1); echo "$R" | cut -c1-80; case $R in Applied*) break;; esac; done
dispatch doc-read --issue INFRA-6722 --artifact ci-lanes-md 2>/dev/null | grep '#15475 (INFRA-9586)' | cut -c1-330
