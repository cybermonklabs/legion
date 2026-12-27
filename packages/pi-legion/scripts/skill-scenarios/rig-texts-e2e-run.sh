#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -ne 3 ]; then
  echo 'usage: rig-texts-e2e-run.sh <label-texts.sh runfile> <rig binaries runfile> <case adapter runfile>' >&2
  exit 2
fi
runfiles=${TEST_SRCDIR:?Bazel sets TEST_SRCDIR for a test}
key=rig_test_binaries
LEGION_GO_RIG_CASE_CAP_TARGET=${LEGION_CASE_CAP_TARGET:?the test declares its case cap} \
  LEGION_GO_RIG_CASE_CAPS=${LEGION_CASE_CAPS:?the test declares its case caps} \
  LEGION_GO_RIG_CASE_CAP_CHECK=${LEGION_CASE_CAP_CHECK:?the test declares its case cap check} \
  LEGION_GO_RIG_ADAPTER=$3 \
  RIG_TEXTS_BIN=${TEST_TMPDIR:?Bazel sets TEST_TMPDIR for a test}/label-texts \
  RIG_TEXTS_REQUIRE_PREBUILT=1 RIG_TEXTS_PREBUILT_CHECKOUT=$runfiles/_main \
  RIG_TEXTS_PREBUILT_DIR=$runfiles/$2 RIG_TEXTS_PREBUILT_KEY=$key RIG_TEXTS_TREE_KEY=$key \
  exec bash "$runfiles/$1" build
