#!/usr/bin/env bash
# bundle.sh <out.tar.gz>: the sets and the tools that count.sh reads on the cluster
set -euo pipefail
E=/legion/scratch/tmp/el; d=$(mktemp -d); trap 'rm -rf -- "$d"' EXIT; mkdir $d/sets
cp $E/probe/{write.ts,read-go-text.ts,zz_probe_test.go.txt} $E/s/uniq.py $d/
for n in texts page3u empties tables rev open twoq; do ln -s $E/jr/$n.jsonl $d/sets/$n.jsonl; done
ln -s /legion/scratch/tmp/rl23184/s/g.jsonl $d/sets/grid.jsonl
tar -C $d -chzf "$1" .; ls -la "$1"; sha256sum "$1"
