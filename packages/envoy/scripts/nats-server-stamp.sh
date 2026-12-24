#!/usr/bin/env bash
# Prints, one a line, the go flags of the stamp rule for a build or test outside Bazel that links
# the nats-server that go.mod names: -buildvcs=false, since nats-server's init would otherwise put
# this checkout's commit in gitCommit, and an -ldflags whose -X stamps bazel/go/nats_server_stamp.bzl's
# value. Its arguments are other linker flags for that same -ldflags, since go keeps only the last
# -ldflags it is given.
#
#   go build $(packages/envoy/scripts/nats-server-stamp.sh) -o natsd ./internal/testnats/cmd/natsd
#   mapfile -t stamp < <(packages/envoy/scripts/nats-server-stamp.sh -s -w)
#   go build "${stamp[@]}" -o natsd ./internal/testnats/cmd/natsd
set -euo pipefail

value_file="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd)/bazel/go/nats_server_stamp.bzl"
value=$(sed -n 's/^NATS_SERVER_GIT_COMMIT = "\([0-9a-f]\{7,40\}\)"$/\1/p' "$value_file")
if [[ -z "$value" || "$value" == *$'\n'* ]]; then
  printf 'nats-server-stamp.sh: %s holds no single line NATS_SERVER_GIT_COMMIT = "<hex commit>"\n' "$value_file" >&2
  # A caller hands this output to go as arguments, where this script's status is lost, so a flag
  # that go refuses stops the build rather than letting it run unstamped.
  printf '%s\n' -nats-server-stamp-unreadable
  exit 1
fi
linker=("$@" "-X=github.com/nats-io/nats-server/v2/server.gitCommit=$value")
printf '%s\n' -buildvcs=false "-ldflags=${linker[*]}"
