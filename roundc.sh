#!/usr/bin/env bash
# roundc.sh <run id> <dir>: every job of a Claude Code round, its counts and its verdict
cd /legion/scratch/tmp/tester; ./runev.sh "$1" "$2" > "$2.out" 2>&1; ./kills.sh "$2"
for f in $(find "$2" -name notes.jsonl | sort); do echo "== notes $(echo $f | cut -d/ -f2) $(echo $f | awk -F/ '{print $(NF-1)}')"; jq -r '[.count,"busy=\(.isBusy)","held=\(.isHeld)",.mode,"rows=\(.rows)"]|join(" ")' $f | head -10; done
for n in other-mode-after-the-upgrade corrected-words retry-with-its-own-key late; do for f in $(find "$2" -name "$n.jsonl"); do echo "== $(echo $f | cut -d/ -f2) $n"; cut -c1-330 $f; done; done
for f in $(find "$2" -name verdict.json); do echo "--- $(echo $f | cut -d/ -f2): $(jq -r '"\(.verdict) \(.reason // "" | tostring)"' $f | cut -c1-600 | head -9)"; done
for f in $(find "$2" -name '*.log' -path '*tester-*' -maxdepth 3); do grep -aE '^(FAIL|REFUSED)' $f | cut -c1-300; done
