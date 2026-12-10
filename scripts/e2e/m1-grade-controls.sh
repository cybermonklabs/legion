#!/usr/bin/env bash
# A diagnostic, never merged: one arm of the launcher's budget-owner controls on a GitHub-hosted
# runner. A control lays a private overlay over a tree's own launcher tests (go's -overlay), runs one
# selected original test in a child, forces that test's one budget read to fail, and reads whether
# what the test had acquired was ended by the test's own end. At the base the control's parent fails
# by name, with `M1 missing ownership: `; at the head it passes, with `M1CONTROL verdict=owned`. The
# fifteen variants of this population run their child as PID 1 of a PID namespace of its own, or
# start tests that do, through the tests' own `sudo -n unshare --pid --fork --mount-proc`, which
# takes a full kernel and passwordless sudo: a GitHub-hosted ubuntu-24.04 runner has both. The
# role-namespace tests among them also probe for an unprivileged user namespace of their own
# (rolenamespace_test.go, requireRoleNamespaces), which that runner's AppArmor sysctl refuses until
# it is turned off, as the daemon-go job turns it off before its race tests
# (.github/workflows/ci-job-daemon-go.yaml): the script turns it off and proves it the same way.
#
# testdata/m1-grade-controls/arm.json names the arm this checkout runs, B (the base) or F (the
# head), with the commit and tree it is pinned to, and testdata/m1-grade-controls/m1_grade_controls.py
# makes the run; its header says what it binds, what it reuses unchanged and how it judges. In the
# frozen order the run makes each of the 15 variants' three planned observations of its arm, 45 in
# all, each variant compiled once with its overlay and then run 1, 2, 3; at F it then runs the
# population's 6 ordinary roots once each from the head's own test binary. One run is the three
# observations: nothing is retried, and an observation that is not the expected one is recorded and
# stops the run, so no later one starts. At B the expected observation is a failing run, the failure
# the control predicts, and the tally says so; it is never read as a pass.
#
# The run binds its checkout before its first step: the checkout must be one commit whose only
# parent is the pinned commit, and its tree without this diagnostic's own paths must be the pinned
# tree, file by file on disk. So it is dispatch_only:
#   gh workflow run e2e.yaml --repo cybermonklabs/legion --ref <branch> -f script=m1-grade-controls
# whose checkout is that branch's head, never a label's merge commit or the nightly's main.
#
# It needs go at the version packages/daemon/go.mod names, git, python3, sudo, and util-linux's
# unshare and setsid, all on that runner, and jj as the worker image ships it, which the job
# installs. It compiles on the runner, reads the Go module proxy for the modules the launcher's
# tests import, starts no PostgreSQL, no NATS server and no container, and needs no secret. No run
# of it has been timed: the row's limit is 150 minutes, and the run starts no further step once 125
# of them are spent, so that it ends and writes its tally inside the limit.
#
# M1_GRADE_CONTROLS_EVIDENCE_DIR (default a fresh directory under TMPDIR, or /tmp, kept and printed)
# gets the evidence as the run goes: context.json, each step's output and record under raw/, each
# control run's own files under evidence/, one record per observation under observations/,
# ledger.jsonl and, last, summary.json. The run's last line is `M1 GRADE <arm> CI PASS`, `FAIL` or
# `UNKNOWN`, and its exit status is 0 only for PASS: every planned observation of the arm with a
# verified record of its expected outcome. It exits 1 for a contrary or failed observation and 2
# otherwise.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
check=prerequisites
refuse() { echo "FAIL $check: $*" >&2; exit 2; }

for tool in python3 git go sudo unshare setsid; do
  command -v "$tool" >/dev/null || refuse "$tool is not on PATH"
done
check=user-namespaces
sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0 || true
unshare --user --map-root-user true || refuse "the runner refuses an unprivileged user namespace"
evidence=${M1_GRADE_CONTROLS_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-m1-grade-controls-evidence.XXXXXXXX")}
mkdir -p "$evidence"
# The work root is a new directory of a fresh one: the run refuses a work root that exists. It
# holds the children's TMPDIR and HOME, so it sits outside /tmp, under the runner's own temporary
# directory: a role namespace mounts its own /tmp over the machine's, and the launcher's tests put
# a role's layout under HOME for that reason (namespaceScratch in rolenamespace_test.go), as the
# daemon-go job's Bazel runs do.
check=work-root
[ -n "${RUNNER_TEMP:-}" ] || refuse "RUNNER_TEMP is not set: the work root must sit outside /tmp"
work=$(mktemp -d -p "$RUNNER_TEMP")
case $work in /tmp/*) refuse "the work root $work is under /tmp" ;; esac
echo "evidence directory: $evidence"
echo "work root: $work/m1r"
exec python3 -B -u "$root/scripts/e2e/testdata/m1-grade-controls/m1_grade_controls.py" \
  --root "$root" --evidence "$evidence" --work "$work/m1r"
