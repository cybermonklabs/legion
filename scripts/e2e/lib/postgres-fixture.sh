# shellcheck shell=bash

# shellcheck disable=SC2034 # callers read the local image tag after sourcing this file
postgres_fixture_image=legion-built/bazel/images/postgres:postgres

load_postgres_fixture() (
  cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." &&
    bazel run //bazel/images/postgres:postgres_built_load
)
