#!/usr/bin/env bash
set -euo pipefail

socket=$1 postgres=$2 builder=$3 workspace=$4 manifest=$5
url="postgres://postgres@localhost/postgres?host=$socket&sslmode=disable"
runfiles=$PWD/$builder.runfiles
DISPATCH_TEST_DATABASE_URL=$url BROKER_TEST_DATABASE_URL=$url DISPATCH_TEST_BAZEL_TEMPLATE=1 \
  DISPATCH_MANAGING_STOP_FIXTURE=build DISPATCH_MANAGING_STOP_MANIFEST="$PWD/$manifest" GO_TEST_WRAP=0 \
  TMPDIR=$socket TEST_TMPDIR=$socket TEST_SRCDIR=$runfiles TEST_WORKSPACE=$workspace RUNFILES_DIR=$runfiles \
  PATH="$PWD/$(dirname -- "$postgres"):$PATH" \
  "$builder" -test.v -test.timeout=60s -test.run='^TestManagingArchitectCannotUndoAStopThatReachedItsChild$'
