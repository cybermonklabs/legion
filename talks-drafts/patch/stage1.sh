#!/bin/bash
set -e
T=/legion/scratch/tmp/talks; W=/legion/workspaces/cybermonklabs/legion/infra-10516.talks
cp $T/patch/key_fill_leaves_conversations_test.go $W/packages/envoy/internal/dispatch/store/
python3 $T/patch/control5.py do
git -C $W diff --stat -- packages/envoy/internal/dispatch/store/migrations
$T/run.sh leave-red ./internal/dispatch/store 'NoTableOfDismissals|PastConversations' -timeout 6m || true
python3 $T/patch/control5.py undo
git -C $W diff --stat -- packages/envoy/internal/dispatch/store/migrations
