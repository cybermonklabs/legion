#!/usr/bin/env bash
set -euo pipefail

socket=$1 postgres=$2 builder=$3 workspace=$4 manifest=$5
url="postgres://postgres@localhost/postgres?host=$socket&sslmode=disable"
root=$PWD
runfiles=$root/$builder.runfiles
package=${0%/*}
package=${package#"$root"/}
cd -- "$runfiles/$workspace/$package"
DISPATCH_TEST_DATABASE_URL=$url BROKER_TEST_DATABASE_URL=$url DISPATCH_TEST_BAZEL_TEMPLATE=1 \
  DISPATCH_MANAGING_STOP_FIXTURE=build DISPATCH_MANAGING_STOP_MANIFEST="$root/$manifest" GO_TEST_WRAP=0 \
  TMPDIR=$socket TEST_TMPDIR=$socket TEST_SRCDIR=$runfiles TEST_WORKSPACE=$workspace RUNFILES_DIR=$runfiles \
  PATH="$root/$(dirname -- "$postgres"):$PATH" \
  exec "$root/$builder" -test.v -test.timeout=60s -test.run='^TestManagingArchitectCannotUndoAStopThatReachedItsChild$'
