#!/usr/bin/env bash
set -euo pipefail
root=$(git rev-parse --show-toplevel)
here=$root/packages/envoy/loadtest/testdata/fillcompat
out=${FILL_COMPAT_OUT:-${TEST_UNDECLARED_OUTPUTS_DIR:-/work/fillcompat}}
commits=("$@")
if [ ${#commits[@]} = 0 ]; then
  commits=(084016198370407558ea2867f7446afc1e1ef30c f860341665d982f7cabc517f5904162d4977b4d6)
fi
work=$(mktemp -d)
cleanup() {
  for tree in "$work"/target-*; do
    [ ! -d "$tree" ] || git -C "$root" worktree remove --force "$tree"
  done
  rm -rf -- "$work"
}
trap cleanup EXIT
mkdir -p "$out"
for commit in "${commits[@]}"; do
  [[ $commit =~ ^[a-f0-9]{40}$ ]] || { echo "commit must contain 40 lowercase hexadecimal digits" >&2; exit 2; }
  if ! git cat-file -e "$commit^{commit}" 2>/dev/null; then
    git fetch --no-tags --depth=1 origin "$commit"
  fi
  short=${commit:0:7}
  tree=$work/target-$short
  git worktree add --detach "$tree" "$commit"
  mkdir -p "$tree/packages/envoy/cmd/loadtest-fill-fixture"
  cp "$here/generate.go" "$tree/packages/envoy/cmd/loadtest-fill-fixture/main.go"
  if ! git -C "$tree" grep -q 'func (s \*Store) DrainSearchItemsQueue(' -- packages/envoy/internal/dispatch/store; then
    printf '%s absent worker DrainSearchItemsQueue\n' "$commit"
    cat >"$tree/packages/envoy/cmd/loadtest-fill-fixture/worker.go" <<'GO'
package main

import (
    "context"
    "fmt"
    "github.com/sjawhar/envoy/internal/dispatch/store"
)

var workerPresent = false

func drainWorker(context.Context, *store.Store) error {
    return fmt.Errorf("target has no DrainSearchItemsQueue worker")
}
GO
  else
    cat >"$tree/packages/envoy/cmd/loadtest-fill-fixture/worker.go" <<'GO'
package main

import (
    "context"
    "github.com/sjawhar/envoy/internal/dispatch/store"
    "github.com/sjawhar/envoy/internal/dispatch/versions"
)

var workerPresent = true

func drainWorker(ctx context.Context, db *store.Store) error {
    _, err := db.DrainSearchItemsQueue(ctx, versions.HeadForm)
    return err
}
GO
  fi
  (cd "$tree/packages/envoy" && GOWORK=off CGO_ENABLED=0 GOPROXY=https://proxy.golang.org GOSUMDB=sum.golang.org GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE= go build -trimpath -buildvcs=false -o "$work/generate-$short" ./cmd/loadtest-fill-fixture)
  "$work/generate-$short" -commit "$commit" -seed "$here/seed.sql" -edges "$here/edges.sql" -out "$out/$short"
  "$work/generate-$short" -commit "$commit" -seed "$here/seed.sql" -edges "$here/edges.sql" -out "$work/repeat-$short"
  bash "$here/compare.sh" "$out/$short" "$work/repeat-$short"
  echo "$commit every fixture file reproduced byte for byte"
  sha256sum "$out/$short"/*
  git worktree remove --force "$tree"
done
printf 'target-own fixtures: %s\n' "$out"
