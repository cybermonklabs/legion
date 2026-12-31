#!/usr/bin/env bash
# people-lostnext-gen.sh: write every generated file of the follow-up to the lost projects, and print the difference packed
bad=0; step() { echo "== $*"; "$@" 2>&1 | tail -15 | cut -c1-300; rc=${PIPESTATUS[0]}; echo "GEN_EXIT $rc"; [ "$rc" = 0 ] || bad=1; }
git status --short | head -5
step go -C packages/envoy run ./cmd/dispatch openapi
step go -C packages/envoy run -tags testhooks ./cmd/dispatch openapi
step bun install --frozen-lockfile
step bash -c 'cd packages/contracts && bun run gen:go'
step bash -c 'cd packages/contracts && bun run gen:api'
if ! command -v bazel >/dev/null; then . .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" && chmod +x "$tools/bazel" && export PATH="$tools:$PATH"; fi
step bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m run --jobs=4 --spawn_strategy=local //:gazelle
git status --short | head -40
echo DIFF-BEGIN; git add -A . && git diff --cached --binary HEAD | gzip -9c | base64 -w 180; echo DIFF-END
echo "GEN_ALL_EXIT $bad"; exit $bad
