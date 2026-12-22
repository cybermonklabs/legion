#!/usr/bin/env bash
# The live proof of the parent-status rule switched on for a project: a scratch Dispatch that
# starts with the project in DISPATCH_PARENT_STATUS_RULE_PROJECTS repairs the closed parent that
# holds an open child and logs the repair count and the time to read the candidates. It refuses a
# person's close of a parent while its child is open and reopens the closed ancestors of a
# person's reopened child. The whole daemon starts
# nothing for the repaired parent and asks for its status once, after its last child closes, which
# Dispatch takes as its one done. The driver
# (packages/daemon/internal/daemon/parent_rule_on_live_test.go, which this script builds with
# `-tags e2e`) makes the run twice, each on a rig of its own: with the project listed, where each
# of its five checks must give the rule's verdict, and with another project listed in its place,
# where each must give its rule-absent verdict. Each check
# prints `== <run>/<name>`, what it drove and read, and one line `ok <run>/<name>` or
# `FAIL <run>/<name>`; scripts/e2e/docs/parent-rule-on.md says what each holds.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), bun (after `bun install` at the checkout's root), awk and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/parent-rule-on.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on; the
# driver also creates Dispatch's database on the same server (its role must be allowed to create
# and drop databases, and the server must offer the pgvector extension, which Dispatch's migrations
# create) and drops it on exit. That server must be this machine's: prerequisites refuses a host
# that is not 127.0.0.1, localhost or ::1 with exit 2, before it builds or starts anything. This
# script starts no database. The broker is the run's own: a nats-server from LEGION_E2E_NATS_BIN,
# or the one built at packages/envoy's pin. PARENT_RULE_ON_EVIDENCE_DIR (default a fresh directory
# under TMPDIR, or /tmp when it is unset, kept and printed) keeps the transcript, the
# nats-server's log, the driver's output and, for each run, a directory of its own with the
# daemon's log, Dispatch's and what each `dispatch` command printed. Nothing reaches github.com or
# a deployed Dispatch.
# The run around the driver is lib/live-daemon-proof.sh's, under a test deadline of 30 minutes: each
# of the two runs walks its issue to done with a scratch Dispatch of its own. The last check in
# both runs waits for the daemon to apply the child's close before judging the daemon's writes.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
require_dispatch_cli
live_daemon_proof 'parent rule on' parent-rule-on TestParentRuleOnLive "${PARENT_RULE_ON_EVIDENCE_DIR:-}" 30m
