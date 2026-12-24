# shellcheck shell=bash

postgres_fixture_image=legion-built/bazel/images/postgres:postgres

load_postgres_fixture() (
  cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." &&
    bazel run //bazel/images/postgres:postgres_built_load
)
