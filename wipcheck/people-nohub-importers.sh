#!/usr/bin/env bash
# people-nohub-importers.sh: the whole tests of each package of both modules that imports internal/cipher/config, but cmd/cipherd, which people-nohub-wide.sh runs
set -uo pipefail
export GOMAXPROCS=8
printf 'NOHUB_HEAD %s\n' "$(git rev-parse HEAD)"
bad=0; stamp=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1
for module in packages/envoy packages/envoy/infra; do
  mapfile -t importers < <(go -C "$module" list -tags testhooks -f '{{.ImportPath}} {{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}' ./... |
    awk '{ for (i = 1; i <= NF; i++) if ($i == "github.com/sjawhar/envoy/internal/cipher/config") { print $1; next } }' | grep -v '/cmd/cipherd$')
  printf 'NOHUB_IMPORTERS %s %d: %s\n' "$module" "${#importers[@]}" "${importers[*]}"
  go -C "$module" test -tags testhooks -ldflags="$stamp" -count=1 -p 2 -timeout 30m "${importers[@]}" 2>&1 | grep -E '^\s*--- FAIL|^(ok|FAIL|panic|\?)|_test\.go:[0-9]+: ' | grep -vE '> (POST|PUT|GET) ' | cut -c1-500; rc=${PIPESTATUS[0]}
  printf 'NOHUB_IMPORTERS_%s_EXIT %d\n' "${module##*/}" "$rc"; [ "$rc" = 0 ] || bad=1
done
printf 'NOHUB_IMPORTERS_EXIT %d\n' "$bad"; exit "$bad"
