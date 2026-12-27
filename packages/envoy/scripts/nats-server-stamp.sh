#!/usr/bin/env bash
set -euo pipefail

value_file="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd)/bazel/go/nats_server_stamp.bzl"
value=$(sed -n 's/^NATS_SERVER_GIT_COMMIT = "\([0-9a-f]\{7,40\}\)"$/\1/p' "$value_file") || value=
if [[ -z "$value" || "$value" == *$'\n'* ]]; then
  printf 'nats-server-stamp.sh: %s holds no single line NATS_SERVER_GIT_COMMIT = "<hex commit>"\n' "$value_file" >&2
  printf '%s\n' -nats-server-stamp-unreadable
  exit 1
fi
linker=("$@" "-X=github.com/nats-io/nats-server/v2/server.gitCommit=$value")
printf '%s\n' -buildvcs=false "-ldflags=${linker[*]}"
