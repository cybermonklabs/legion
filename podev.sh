#!/usr/bin/env bash
# podev.sh <run id> <dir>: verdict lines and slim evidence of a pod run
cd /legion/scratch/tmp/tester; id=$(gh run view "$1" -R cybermonklabs/legion --json jobs --jq '.jobs[0].databaseId')
gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/$id/logs 2>/dev/null | sed 's/^[0-9T:.Z-]* //' > "$2.log"
grep -aE '^(PASS|FAIL|REFUSED|LIST) |^[a-z-]+ (passed|failed)$|##\[error' "$2.log" | cut -c1-1500
A=$(gh api repos/cybermonklabs/legion/actions/runs/$1/artifacts --jq '.artifacts[0].id'); rm -rf "$2"; mkdir "$2"; cd "$2"
gh api repos/cybermonklabs/legion/actions/artifacts/$A/zip > a.zip 2>/dev/null; unzip -qo a.zip 'logs/*' 2>/dev/null
unzip -p a.zip evidence.tar.zst | tar --zstd -x --exclude='*images*' --exclude='*/stack/*' 2>&1 | tail -1; rm -f a.zip
find . -name verdict.json -exec jq -r .reason {} \; | cut -c1-900 | head -30
