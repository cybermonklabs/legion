#!/bin/bash
# fetch.sh <name of the log>: brings the files of a run (--artifacts) to runs/<name>.d
cd /work/infra-8609/dispatch-acp/live2/runs || exit 2
r=$(awk 'match($0,/run 2026[0-9TZ]+-[0-9a-f]+-[0-9a-f]+/) {print substr($0,RSTART+4,RLENGTH-4); exit}' "$1.log")
[ -n "$r" ] || { echo "UNKNOWN: no run in $1.log"; exit 1; }
rm -rf "$1.d" && mkdir "$1.d" && gsutil -q cp "gs://theorem-build-io/out/legion/$r/artifacts.tar.gz" "$1.d.tgz" &&
  tar -xzf "$1.d.tgz" -C "$1.d" --no-same-owner && (cd "$1.d" && find . -type f -size +0 -printf '%s %p\n')
