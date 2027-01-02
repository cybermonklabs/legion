#!/usr/bin/env bash
# usage: remote.sh <commit> <out dir> <patch or -> <body.sh> <file>...
set -euo pipefail
commit=$1 out=$2 patch=$3 body=$4; shift 4
cd "$TMPDIR/doctree"; mkdir -p "$out"; rm -f change.patch; [ "$patch" = - ] && : > change.patch || cp "$patch" change.patch
pack=$(tar -cz change.patch "$body" "$@" | base64 -w0); echo "packed ${#pack} bytes"
"$LEGION_REMOTE_TEST" --ref "$commit" --artifacts /work/moved --cpus 8 --mem 24Gi --out "$out/run.log" \
  --sh "mkdir -p /work/tmp/tool && echo $pack | base64 -d | tar -C /work/tmp/tool -xz && bash /work/tmp/tool/$body /work/tmp/tool" 2>&1 | cut -c1-400 | tail -60
grep -oE 'gs://[^ ]+/artifacts\.tar\.gz' "$out/run.log" | tail -1 > "$out/artifacts.url"; cat "$out/artifacts.url"
