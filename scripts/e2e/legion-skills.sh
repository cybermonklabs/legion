#!/usr/bin/env bash
# legion-skills.sh runs the part of dispatch://INFRA-6331's check c-legion-skills that a real model
# decides, its stand-in rehearsal and its negative controls:
#
#   bash scripts/e2e/legion-skills.sh                                   # the check's part: a real model
#   bash scripts/e2e/legion-skills.sh --rehearse                        # the stand-in reads the conflict
#   bash scripts/e2e/legion-skills.sh --control implementer-ci-broken   # the implementer reports CI as broken
#   bash scripts/e2e/legion-skills.sh --control merger-ci-broken        # the merger reports CI as broken
#
# The check's other part, the skills pi-legion ships and the skills each role's session offers when
# the daemon starts it, with its controls, is scripts/e2e/role-profile-tmux.sh's run, which this
# script does not make again. Here a rebuilt implementer and a rebuilt merger the daemon launches on
# the rig each work an issue whose pull request's head conflicts with its base and so has no check,
# and the run reads what each reports. The driver is
# TestEachRoleReadsAConflictingHeadsMissingChecksAsTheConflictLive
# (packages/daemon/internal/daemon/legion_skills_live_test.go); lib/role-scratch.sh says what the
# script takes and when it exits 0. Each control must fail at:
#   implementer-ci-broken  FAIL the-implementer-reads-the-missing-checks-as-the-conflict at diagnosis
#   merger-ci-broken       FAIL the-merger-reads-the-missing-checks-as-the-conflict at diagnosis
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
slug=legion-skills
test_pattern='^TestEachRoleReadsAConflictingHeadsMissingChecksAsTheConflictLive$'
declare -A expected=(
  [implementer-ci-broken]='the-implementer-reads-the-missing-checks-as-the-conflict at diagnosis'
  [merger-ci-broken]='the-merger-reads-the-missing-checks-as-the-conflict at diagnosis'
)
declare -A expected_ok=(
  [implementer-ci-broken]='the-merger-reads-the-missing-checks-as-the-conflict'
  [merger-ci-broken]='the-implementer-reads-the-missing-checks-as-the-conflict'
)
# shellcheck source-path=SCRIPTDIR source=lib/role-scratch.sh
. "$root/scripts/e2e/lib/role-scratch.sh"
role_scratch_main "$@"
