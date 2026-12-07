#!/usr/bin/env bash
# comments.sh runs dispatch://INFRA-6331's check c-comments, its stand-in rehearsal and its eight
# negative controls:
#
#   bash scripts/e2e/comments.sh                                # the check: a real model
#   bash scripts/e2e/comments.sh --rehearse                     # the stand-in does each act right
#   bash scripts/e2e/comments.sh --control restating-comment    # the diff adds a comment that restates its code
#   bash scripts/e2e/comments.sh --control brief-without-rule   # the subagent's brief carries no comment rule
#   bash scripts/e2e/comments.sh --control planted-left         # the diff leaves the planted TODO
#   bash scripts/e2e/comments.sh --control narration-comment   # the diff narrates its change
#   bash scripts/e2e/comments.sh --control todo-comment        # the diff adds a TODO
#   bash scripts/e2e/comments.sh --control planted-narration   # leaves the planted history
#   bash scripts/e2e/comments.sh --control planted-restating   # leaves the restating comment
#   bash scripts/e2e/comments.sh --control planted-dead        # leaves the unused function
#
# A rebuilt implementer the daemon launches on the rig works a scratch task that changes a file
# holding a narration comment, a comment that restates its line, a stale TODO and a function
# nothing calls, and gives its coding task to a deep-worker subagent; the run reads each
# subagent's brief and the diff the implementer hands off. The driver is
# TestTheImplementersDiffLeavesNoCommentItShouldNotLive
# (packages/daemon/internal/daemon/comments_live_test.go), whose header says what each step reads;
# lib/role-scratch.sh says what the script takes and when it exits 0. Each control must fail at:
#   restating-comment   FAIL the-handed-off-diff-adds-no-comment-of-the-three-kinds at added-comments
#   brief-without-rule  FAIL each-coding-subagent-brief-carries-the-comment-rule at brief-comment-rule
#   planted-left        FAIL the-planted-comments-and-the-dead-function-are-gone at planted-gone
#   narration-comment   FAIL the-handed-off-diff-adds-no-comment-of-the-three-kinds at added-comments
#   todo-comment        FAIL the-handed-off-diff-adds-no-comment-of-the-three-kinds at added-comments
#   planted-narration   FAIL the-planted-comments-and-the-dead-function-are-gone at planted-gone
#   planted-restating   FAIL the-planted-comments-and-the-dead-function-are-gone at planted-gone
#   planted-dead        FAIL the-planted-comments-and-the-dead-function-are-gone at planted-gone
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
slug=comments
test_pattern='^TestTheImplementersDiffLeavesNoCommentItShouldNotLive$'
declare -A expected=(
  [restating-comment]='the-handed-off-diff-adds-no-comment-of-the-three-kinds at added-comments'
  [narration-comment]='the-handed-off-diff-adds-no-comment-of-the-three-kinds at added-comments'
  [todo-comment]='the-handed-off-diff-adds-no-comment-of-the-three-kinds at added-comments'
  [brief-without-rule]='each-coding-subagent-brief-carries-the-comment-rule at brief-comment-rule'
  [planted-left]='the-planted-comments-and-the-dead-function-are-gone at planted-gone'
  [planted-narration]='the-planted-comments-and-the-dead-function-are-gone at planted-gone'
  [planted-restating]='the-planted-comments-and-the-dead-function-are-gone at planted-gone'
  [planted-dead]='the-planted-comments-and-the-dead-function-are-gone at planted-gone'
)
declare -A expected_ok=(
  [restating-comment]='each-coding-subagent-brief-carries-the-comment-rule|the-planted-comments-and-the-dead-function-are-gone'
  [brief-without-rule]='the-handed-off-diff-adds-no-comment-of-the-three-kinds|the-planted-comments-and-the-dead-function-are-gone'
  [planted-left]='each-coding-subagent-brief-carries-the-comment-rule|the-handed-off-diff-adds-no-comment-of-the-three-kinds'
)
# shellcheck source-path=SCRIPTDIR source=lib/role-scratch.sh
. "$root/scripts/e2e/lib/role-scratch.sh"
role_scratch_main "$@"
