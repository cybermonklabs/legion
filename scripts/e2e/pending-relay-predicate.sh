#!/usr/bin/env bash
# The saved predicate over Dispatch's request lines of its two pending relays,
# GET /api/v1/credential-requests and GET /api/v2/credential-requests: each such line that answered
# 200 names the broker rows and pages its relay read (pending_rows, pending_pages) and that it left
# no continuation unfollowed (pending_continuation_left=false), and none answered 409.
#
#   scripts/e2e/pending-relay-predicate.sh --input <file> \
#     [--expected-rows <n> --expected-pages <n>] [--redacted-out <file>]
#
# --input is a file of Dispatch's log: slog text lines, JSON lines of slog's JSON handler or of
# the Cloud handler, or Cloud Logging entries (a JSON array, or one entry a line) whose
# textPayload or jsonPayload is such a line. lib/pending-relay-predicate.ts reads it and prints
# one JSON object; scripts/e2e/README.md, "pending-relay-predicate.sh", says what it holds.
# Exits 0 pass, 1 fail or evidence_failed, 2 a usage error (the usage on stderr) or no bun on
# PATH, 3 pending: no violation and no 200 line of either relay to judge. --help prints the usage
# and exits 0.
#
# It needs bun on PATH and reads nothing but the input: it calls no route, sets no credential,
# and writes nothing but --redacted-out.
set -euo pipefail

case ${BASH_SOURCE[0]} in */*) here=${BASH_SOURCE[0]%/*} ;; *) here=. ;; esac
command -v bun >/dev/null || {
  echo "pending-relay-predicate.sh: no bun command is on PATH, which runs lib/pending-relay-predicate.ts" >&2
  exit 2
}
exec bun "$here/lib/pending-relay-predicate.ts" "$@"
