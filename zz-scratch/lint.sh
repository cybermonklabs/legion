#!/usr/bin/env bash
# From the root of a full checkout: golangci-lint's new findings over the base, as the tester ran it.
set -uo pipefail
base=c565fefa5b249bc4e5f8ba9c747359dbd0bceea7
head=$(git rev-parse HEAD)
git fetch --quiet --no-tags --filter=blob:none $([ -f "$(git rev-parse --git-dir)/shallow" ] && echo --unshallow) \
  origin "$head" '+refs/heads/main:refs/remotes/origin/main' || exit 9
git cat-file -e "$base^{commit}" || exit 9
go -C tools/quality/cmd/quality build -o /work/tmp/quality . || exit 9
mkdir -p /work/out/q-fix
git worktree add --detach /work/tmp/qfix "$head" >/dev/null 2>&1 || exit 9
/work/tmp/quality report --repo /work/tmp/qfix --base "$base" --tools golangci-lint --out /work/out/q-fix \
  --summary /work/out/q-fix/step.md --deadline 60m
echo "quality report: exit $?"
cat /work/out/q-fix/step.md
