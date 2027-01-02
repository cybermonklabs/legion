#!/bin/bash
# run.sh: TestDismissedConversationsMoveIntoThreads with Mute's migration beside ours, as it stood and as it stands, and without Mute.
S=/legion/workspaces/cybermonklabs/legion/infra-10516.talks/packages/envoy/internal/dispatch/store
M=/legion/scratch/tmp/talks/mute
O=$M/overlay.json
python3 - "$S" "$M" > $O.with <<'PY'
import json,sys,glob,os
s,m=sys.argv[1:]
print(json.dumps({"Replace":{f"{s}/migrations/{os.path.basename(f)}":f for f in glob.glob(m+"/*.sql")}}))
PY
python3 - "$S" "$M" > $O.before <<'PY'
import json,sys,glob,os
s,m=sys.argv[1:]
r={f"{s}/migrations/{os.path.basename(f)}":f for f in glob.glob(m+"/*.sql")}
r[f"{s}/conversations_in_threads_test.go"]=m+"/before_test.go.txt"
print(json.dumps({"Replace":r}))
PY
T='^TestDismissedConversationsMoveIntoThreads$'
echo "== with Mute, as it stands now"; bash /legion/scratch/tmp/talks/run.sh mute-after ./internal/dispatch/store "$T" -overlay $O.with
echo "== with Mute, as it stood (must fail)"; bash /legion/scratch/tmp/talks/run.sh mute-before ./internal/dispatch/store "$T" -overlay $O.before
echo "== without Mute"; bash /legion/scratch/tmp/talks/run.sh mute-none ./internal/dispatch/store "$T"
