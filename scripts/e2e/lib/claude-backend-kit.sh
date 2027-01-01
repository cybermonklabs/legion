#!/usr/bin/env bash
# Builds the Go programs that claude-backend-tmux.sh runs into a directory, its kit: see docs/lib/claude-backend-kit.md.
set -euo pipefail

root=$(cd "$(dirname "$0")/../../.." && pwd)
out=${1:?usage: claude-backend-kit.sh DIR}
mkdir -p "$out"
out=$(cd "$out" && pwd)
# shellcheck source-path=SCRIPTDIR source=nats-server.sh
. "$root/scripts/e2e/lib/nats-server.sh"

cd "$root/packages/daemon"
go build -o "$out/legion" ./cmd/legion
go build -o "$out/legiond" ./cmd/legiond
cd "$root/packages/envoy"
go build -o "$out/envoy-listener" ./cmd/listener
go build -tags testhooks -o "$out/envoy-dispatch" ./cmd/dispatch
go build -o "$out/loopbackhost" ./internal/testnats/cmd/loopbackhost
# shellcheck disable=SC2046 # the stamp is two arguments without spaces of their own
go build $(scripts/nats-server-stamp.sh) -o "$out/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
nats_version=$(GOWORK=off go list -m -f '{{.Version}}' github.com/nats-io/nats-server/v2)
build_nats_server "$root/packages/envoy" "$nats_version" "$out/nats-server"
