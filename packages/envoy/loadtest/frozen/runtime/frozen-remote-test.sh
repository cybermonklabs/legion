#!/usr/bin/env bash

frozen_remote_test_select() {
  local directory runner table runner_digest table_digest
  local -r runner_sha256=509b7a522d7f2e63ac4f8ae71e3c9e0179fd04306599d50e55cf912a73c641f9
  local -r table_sha256=7dcd868db3f97137b9fd006de9f768c28fbcf1dcee8b16f346d44a1703ecf4e9
  [ -n "${FROZEN_REMOTE_TEST_DIR:-}" ] || { echo 'frozen-remote-test: FROZEN_REMOTE_TEST_DIR must name the external runner directory' >&2; return 1; }
  directory=$(cd -- "$FROZEN_REMOTE_TEST_DIR" && pwd -P) || { echo 'frozen-remote-test: cannot read FROZEN_REMOTE_TEST_DIR' >&2; return 1; }
  runner=$directory/legion-remote-test.sh
  table=$directory/pkgcache-env.json
  [ -f "$runner" ] && [ -r "$runner" ] && [ -x "$runner" ] || { echo 'frozen-remote-test: legion-remote-test.sh must be a readable executable file' >&2; return 1; }
  [ -f "$table" ] && [ -r "$table" ] || { echo 'frozen-remote-test: pkgcache-env.json must be a readable file beside legion-remote-test.sh' >&2; return 1; }
  runner_digest=$(sha256sum < "$runner" | cut -c1-64) || return 1
  [ "$runner_digest" = "$runner_sha256" ] || { echo "frozen-remote-test: legion-remote-test.sh SHA-256 mismatch (expected $runner_sha256, got $runner_digest)" >&2; return 1; }
  table_digest=$(sha256sum < "$table" | cut -c1-64) || return 1
  [ "$table_digest" = "$table_sha256" ] || { echo "frozen-remote-test: pkgcache-env.json SHA-256 mismatch (expected $table_sha256, got $table_digest)" >&2; return 1; }
  frozen_remote_test_runner=$runner
  frozen_remote_test_runner_sha256=$runner_digest
  frozen_remote_test_table_sha256=$table_digest
}

frozen_remote_test() {
  local receipt=$1
  shift
  frozen_remote_test_select || return 1
  jq -n --arg runner "$frozen_remote_test_runner_sha256" --arg table "$frozen_remote_test_table_sha256" '{
    schema: "frozen-remote-test/v1",
    kind: "external-runtime-inputs",
    runner: {file: "legion-remote-test.sh", sha256: $runner},
    table: {file: "pkgcache-env.json", sha256: $table,
      source: "deployed /opt/legion-remote-test/pkgcache-env.json", source_revision: null}
  }' > "$receipt" || return 1
  "$frozen_remote_test_runner" "$@"
}
