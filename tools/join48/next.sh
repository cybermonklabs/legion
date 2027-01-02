#!/usr/bin/env bash
# next.sh <scratch branch> <job number> <arrival> <title>: the fixes as one commit, main merged on top, both on the scratch branch; the Job and the eight targets at the merge.
cd /legion/scratch/tmp/edit-size.EMSQLO || exit 1; unset GIT_INDEX_FILE; G="git -C push-clone.git"
old=$(cat join47/fixes-final.sha)
python3 -I join47/fixes.py commit join47/base3.sha join47/fixes.msg join47/fixes-final.sha >/dev/null || exit 1
h=$(cat join47/fixes-final.sha); cp join47/fixes-final.sha join47/fixes.sha; echo "fixes $h"
$G diff --stat "$old" "$h" | cat
$G -c gc.auto=0 fetch --no-tags origin +refs/heads/main:refs/scratch/main 2>&1 | tail -1
m=$($G rev-parse refs/scratch/main); echo "main $m"
$G merge-tree --write-tree --name-only "$h" "$m" > join48/merge.txt; echo "merge exit $?"; grep CONFLICT join48/merge.txt
python3 -I join48/merge4.py "$h" "$m" "$(head -1 join48/merge.txt)" || exit 1
n=$(cat join48/head.sha); echo "merge $n"
$G -c pack.threads=1 -c pack.window=0 -c push.negotiate=true push origin "$n:refs/heads/$1" 2>&1 | tail -1
$G ls-remote origin "refs/heads/$1"
echo "$n" > join46/head.sha
./join46/start.sh review "$2" "$3" 3600 "$4"
date -u +%H:%M:%SZ
k=//packages/envoy/internal/dispatch
run() { gh workflow run test-target.yaml --repo cybermonklabs/legion --ref main -f "tested_sha=$n" -f "labels=$2" -f evidence=target-exit -f "request_id=infra-7364-$1-${n:0:8}"; }
bash join46/targets.sh "$n" > join47/fixes-runs.txt 2>&1
{ run gazelle //:gazelle_test; run norace "$k/docs:docs_norace_compaction_large_test $k/docs:docs_norace_refused_edit_heap_test $k/docs:docs_norace_whole_document_test"; run previous //packages/dispatch:e2e_edit_size_previous; run shard //packages/dispatch:e2e_full_shard_1080; } > join47/other-runs.txt 2>&1
cat join47/fixes-runs.txt join47/other-runs.txt; date -u +%H:%M:%SZ
