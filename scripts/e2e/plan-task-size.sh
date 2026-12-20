#!/usr/bin/env bash
# The live proof of a plan task's size, a whole number of minutes, at the size pull request's head,
# over real Dispatch executables and the whole daemon. The driver
# (packages/daemon/internal/daemon/plan_task_size_live_test.go, which this script builds with
# `-tags e2e` unless LEGION_E2E_SIZE_DRIVER names one) runs three Dispatch builds in turn on one
# disposable database: the version-16 build of 6cece6d2631c, the ordinary build, this checkout with
# its embedded manifest's version lowered to 18 and its content_versions entries dropped, the build
# before the raise that creates size, and the candidate writer, this checkout's own build at 20:
#   - c-size-document: the version-16 build stores plans holding size="90m", "0m" and "10001m";
#     the ordinary build, whose migrations run forward over that store, reads plan_task.size and
#     writes one as the version-16 build does, as its count followed by one `m`; it reads each
#     stored size as the JSON number it counts in every API read and in the daemon's plan read; it
#     takes 1h30m, 2h and 90 in a parse and a creation, writing 90m, 120m and 90m, and refuses 90s
#     and 90M; it keeps a stored size through an unrelated edit and a write repeating it, as 90m or
#     90, takes each write changing a size or giving a task one, through a whole-document upload, a
#     quote-anchored edit, an attribute edit and an insert, and each setting 0 or 10001, and takes a
#     size's removal; it takes a Yjs update giving a task size 45, as a page built at 6cece6d2631c
#     sends it through the document's room, and writes it size="45m", every read giving 45; the
#     candidate writer creates size="90", which the deployed dispatch command lists
#     with doc-read --blocks where LEGION_E2E_SIZE_DISPATCH_CLI names it, changes it, removes it
#     and writes 120, 1 and 10000, every API read giving the JSON number, and refuses each value
#     outside the integer form, 90m, 1h30m and 2d among them, with no stored change; the ordinary
#     build then reads every version the candidate stored, writing each size as <n>m and giving the
#     number <n>;
#   - c-size-plan: over the candidate writer, the daemon takes a plan carrying size="45" and then
#     its second version, which changes only that task's size to 90, while the task's implementer
#     works, and the task, its step, its phase entry and its worker stay as they were.
# The caller supplies the three Dispatch builds (LEGION_E2E_SIZE_V16_BINARY, built at 6cece6d2631c;
# LEGION_E2E_SIZE_READER_BINARY, built with the overlay that lowers the embedded manifest's version
# to 18 and drops its content_versions entries; and LEGION_E2E_SIZE_WRITER_BINARY, this checkout's
# ordinary build), a writable
# TMPDIR, and a disposable loopback
# PostgreSQL with pgvector whose role creates and drops databases (LEGION_TEST_PG_DSN).
# LEGION_E2E_SIZE_DISPATCH_CLI, optional, is the absolute path of an executable dispatch command of
# the pi-envoy release Legion's pods run, such as a wrapper that runs that release's
# dist/dispatch.js with bun; unset, the driver logs that it did not run that read, which stays a
# person's record. The daemon's plan read decodes a size only with the daemon's decoder of a numeric
# attribute value; a daemon package without it fails at its read of the stored size 90. The shared
# wrapper requires go, awk, python3 and libpq, and uses a native nats-server from
# LEGION_E2E_NATS_BIN or builds its pinned version. The daemon's boot also needs git and jj 0.38
# or later. This script builds no Dispatch and changes no production setting; the driver raises only
# its disposable store's block types to the writer's version.
# See docs/plan-task-size.md for the build commands, the observations and the controls.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
: "${TMPDIR:?set TMPDIR to a scratch directory for this run}"
: "${LEGION_E2E_SIZE_V16_BINARY:?name the Dispatch build of 6cece6d2631c}"
: "${LEGION_E2E_SIZE_READER_BINARY:?name the ordinary Dispatch build}"
: "${LEGION_E2E_SIZE_WRITER_BINARY:?name the candidate-writer Dispatch build}"
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'plan task size' plan-task-size TestPlanTaskSizeLive \
  "${PLAN_TASK_SIZE_EVIDENCE_DIR:-}" 20m "${LEGION_E2E_SIZE_DRIVER:-}"
