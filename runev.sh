#!/usr/bin/env bash
# runev.sh <run id> <dir>: every job's result and the evidence of a tester-schedules run, in one call for the list and one for each artifact that is not here yet.
# A run with a file `ended` beside its jobs is complete here and asks GitHub nothing.
cd /legion/scratch/tmp/tester; mkdir -p "$2"; cd "$2"
if [ ! -e ended ]; then
  gh api --paginate "repos/cybermonklabs/legion/actions/runs/$1/artifacts?per_page=100" --jq '.artifacts[]|select(.name|startswith("tester-"))|"\(.id) \(.name)"' > list
  while read -r id name; do
    [ "$(cat "$name/.artifact" 2>/dev/null)" != "$id" ] || continue
    rm -rf -- "${name:?}"; mkdir -p "$name"
    gh api repos/cybermonklabs/legion/actions/artifacts/$id/zip > a.zip 2>/dev/null </dev/null && unzip -qo a.zip -d "$name" && echo "$id" > "$name/.artifact"
    rm -f a.zip
  done < list
fi
for d in tester-*; do echo "=== $d"; find $d -maxdepth 4 -name '*.log' -path '*evidence*' | while read -r f; do grep -aE '^(PASS|FAIL|REFUSED) |host-records-(stack|relay):' "$f" | cut -c1-600; done | sort -u; find $d \( -name 'other-mode-after*.jsonl' -o -name corrected-words.jsonl -o -name late.jsonl -o -name 'side-question-while-away.json' \) -not -path '*launch*' -exec cat {} \; | cut -c1-900; done
