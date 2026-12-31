#!/usr/bin/env bash
# Prints, one a line, the go flags of the stamp rule for each build or test outside Bazel that links
# the nats-server that go.mod names: -buildvcs=false, and an -ldflags whose -X sets nats-server's
# gitCommit to NATS_SERVER_GIT_COMMIT of bazel/go/nats_server_stamp.bzl. nats-server's init() puts
# the build's vcs.revision in gitCommit wherever the build records one, which in a checkout is the
# checkout's own commit, so a stamped build records none.
#
# Its arguments are more linker flags for its -ldflags, since go keeps only the last -ldflags it is
# given; with arguments that line holds spaces, so read the lines into an array:
#
#   go build $(scripts/nats-server-stamp.sh) -o natsd ./internal/testnats/cmd/natsd
#   go test $(scripts/nats-server-stamp.sh) -run '^TestTheRuleStampsTheModuleBuiltServers$' ./internal/testnats/
#   mapfile -t stamp < <(scripts/nats-server-stamp.sh -s -w)
#   CGO_ENABLED=0 go build "${stamp[@]}" -o natsd ./internal/testnats/cmd/natsd
#
# Every script and workflow that runs go build or go test outside Bazel on a package that links
# github.com/nats-io/nats-server/v2/server passes its flags, whether or not a test there reads the
# stamp, and cmdtest's builds take them too.
#
# A missing value file, or one with no single NATS_SERVER_GIT_COMMIT = "<hex commit>" line, makes it
# exit 1 and print a flag that go refuses, so a build that takes its output as arguments stops
# rather than running unstamped.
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
