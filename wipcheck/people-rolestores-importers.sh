#!/usr/bin/env bash
# people-rolestores-importers.sh MODULE: the whole tests of each package of MODULE that imports natsgrant or natscallout, but the listener's, the broker's and Dispatch's programs, which Bazel runs
set -uo pipefail
export GOMAXPROCS=8
printf 'ROLES_IMPORTERS_HEAD %s\n' "$(git rev-parse HEAD)"
module=$1; stamp=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1
mapfile -t importers < <(go -C "$module" list -tags testhooks -f '{{.ImportPath}} {{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}' ./... |
  awk '{ if ($1 ~ /\/natsgrant$|\/natscallout$/) { print $1; next } for (i = 2; i <= NF; i++) if ($i == "github.com/sjawhar/envoy/natsgrant" || $i == "github.com/sjawhar/envoy/internal/cipher/natscallout") { print $1; next } }' | grep -vE '/cmd/(listener|cipherd|dispatch)$')
printf 'ROLES_IMPORTERS %s %d: %s\n' "$module" "${#importers[@]}" "${importers[*]}"
go -C "$module" test -tags testhooks -ldflags="$stamp" -count=1 -p 2 -timeout 40m "${importers[@]}" 2>&1 | grep -E '^\s*--- FAIL|^(ok|FAIL|panic|\?)|_test\.go:[0-9]+: ' | grep -vE '> (POST|PUT|GET) ' | cut -c1-500; rc=${PIPESTATUS[0]}
printf 'ROLES_IMPORTERS_%s_EXIT %d\n' "${module##*/}" "$rc"; exit "$rc"
