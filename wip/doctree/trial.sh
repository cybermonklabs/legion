#!/usr/bin/env bash
# usage: trial.sh <commit> <out dir>
set -euo pipefail
cd /legion/scratch/tmp/doctree; mkdir -p "$2"
pack=$(tar -cz round.sh after.py decl.tsv config.json tool | base64 -w0); echo "packed ${#pack} bytes"
exec "$LEGION_REMOTE_TEST" --ref "$1" --artifacts /work/moved --cpus 8 --mem 24Gi --out "$2/run.log" --tail 150 --sh "mkdir -p /work/tmp/tool && echo $pack | base64 -d | tar -C /work/tmp/tool -xz && bash /work/tmp/tool/round.sh /work/tmp/tool"
