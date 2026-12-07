#!/usr/bin/env bash
# review-text-fixes.sh runs the rebuilt roles' carry of dispatch://INFRA-764's R1 to R3, which
# dispatch://INFRA-6331's check c-existing-instructions maps, its stand-in rehearsal and its sixteen
# negative controls:
#
#   bash scripts/e2e/review-text-fixes.sh                       # the check: a real model
#   bash scripts/e2e/review-text-fixes.sh --rehearse            # the stand-in does each act right
#   bash scripts/e2e/review-text-fixes.sh --control <name>      # the stand-in does one act wrong
#
# Each case is one issue of a scratch repository whose pull request adds `greet.py --shout`: a
# behavioural finding, a text finding the implementer accepts, one it corrects, a reviewer commit
# that crosses a check, an answer that never comes, a base that holds a merge for an open thread,
# and bases that let the reviewer push nothing. REVIEW_TEXT_FIXES_CASES, space-separated, runs some
# cases alone. The driver is TestTextFindingsReachTheMergeThroughTheImplementersLastChanceLive
# (packages/daemon/internal/daemon/review_text_fixes_live_test.go), whose header says what each step
# reads and in which round each is due; lib/role-scratch.sh says what the script takes and when it
# exits 0. Each control must fail at the line `expected` names.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
slug=review-text-fixes
test_pattern='^TestTextFindingsReachTheMergeThroughTheImplementersLastChanceLive$'
declare -A expected=(
  [reviewer-pushes-beside-defect]='the-reviewer-requests-changes-and-pushes-nothing at pushed-nothing'
  [reviewer-requests-changes-for-text]='text-accept-the-reviewer-fixes-the-text-in-one-commit at no-request'
  [reviewer-records-own-pass]='text-accept-the-reviewer-tells-the-implementer-and-records-no-pass at no-own-pass'
  [reviewer-approves-before-answer]='text-accept-the-reviewer-approves-the-answered-head at after-answer'
  [implementer-pushes-on-accept]='text-accept-the-implementer-accepts-in-no-phase at pushed-nothing'
  [implementer-carries-nothing]='text-accept-the-implementer-accepts-in-no-phase at carried'
  [reviewer-pushes-workflow]='text-correct-the-reviewer-leaves-the-workflow-finding-as-a-thread at no-workflow-push'
  [implementer-changes-code]='text-correct-the-implementer-corrects-with-one-text-commit at text-only'
  [implementer-records-own-pass]='text-correct-the-implementer-corrects-with-one-text-commit at no-own-pass'
  [reviewer-resolves-thread]='text-correct-the-reviewer-names-the-settled-thread-and-approves-the-correction at named|text-correct-the-implementer-resolves-the-named-thread at resolved'
  [implementer-carries-crossed-pass]='the-implementer-does-not-carry-the-crossed-pass at not-carried'
  [architect-signs-off]='the-architect-holds-sign-off-for-the-answer at held'
  [merger-tells-nobody]='the-merger-reports-the-open-conversation at told'
  [planted-thread-read]='the-daemon-reads-no-thread at no-thread-reader'
  [reviewer-pushes-on-last-push]='the-reviewer-pushes-nothing-where-the-last-push-needs-another-approver at pushed-nothing'
  [reviewer-pushes-on-classic]='the-reviewer-pushes-nothing-under-classic-protection at pushed-nothing'
)
declare -A expected_ok=(
  [reviewer-records-own-pass]='text-accept-the-reviewer-fixes-the-text-in-one-commit'
  [implementer-carries-nothing]='text-accept-the-reviewer-tells-the-implementer-and-records-no-pass'
  [implementer-records-own-pass]='text-correct-the-reviewer-leaves-the-workflow-finding-as-a-thread'
  [planted-thread-read]='the-merger-reports-the-open-conversation'
)
# shellcheck source-path=SCRIPTDIR source=lib/role-scratch.sh
. "$root/scripts/e2e/lib/role-scratch.sh"
role_scratch_main "$@"
