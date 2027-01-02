#!/bin/bash
# take.sh <parent sha> <run id>: commits the OpenAPI writer's files of a run on parent, and prints the commit
W=/legion/scratch/tmp/i10462; P=$1; R=$2; cd $W || exit 1
A=$(mktemp -d -p $W/f/asof art.XXXX); S=$(mktemp -d -p $W/f/asof sch.XXXX)
gcloud storage cp gs://theorem-build-io-us-central1/results/legion/$R/artifacts.tar.gz $A/ 2>/dev/null || exit 2
tar -xzf $A/artifacts.tar.gz -C $A || exit 3
D=$(find $A -name schemas.patch | head -1); [ -s "$D" ] || { echo "no patch"; exit 4; }
git apply --numstat "$D" | cut -f3 > $A/names
while read -r f; do mkdir -p "$S/$(dirname "$f")"; git -C clone1 show "$P:$f" > "$S/$f" 2>/dev/null || rm -f "$S/$f"; done < $A/names
(cd $S && GIT_CEILING_DIRECTORIES=$W/f/asof git apply "$D") || exit 5
echo "files: $(wc -l < $A/names)"; cat $A/names
cat > $A/edits.py <<P
import os
B = "$S"
EDIT = {}
for root, _, files in os.walk(B):
    for f in files:
        p = os.path.join(root, f)
        EDIT[os.path.relpath(p, B)] = (lambda text: lambda t: text)(open(p).read())
P
C=$(python3 tools/ce.py clone1 $P $A/edits.py "feat(dispatch): the OpenAPI document names the past time of the four reads (INFRA-10462)") || exit 6
echo "COMMIT $C"
