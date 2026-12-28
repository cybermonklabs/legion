#!/usr/bin/env bash
cd "$(git rev-parse --show-toplevel)" || exit 1
bunx knip --no-progress > /tmp/knip-after.txt 2>&1
git checkout -q 3234f01944bc3c23ddb5e1513de57539a08730b3 -- packages scripts
bunx knip --no-progress > /tmp/knip-before.txt 2>&1
wc -l /tmp/knip-before.txt /tmp/knip-after.txt
diff <(tr -s ' ' < /tmp/knip-before.txt) <(tr -s ' ' < /tmp/knip-after.txt); echo "knip diff rc=$?"
