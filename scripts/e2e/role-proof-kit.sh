#!/usr/bin/env bash
set -euo pipefail
umask 077

: "${TMPDIR:?run this step in a daemon Go build Job}"
: "${LEGION_E2E_CASE_RECEIPTS:?run this step in a daemon Go build Job}"
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
subject=$(git -C "$root" rev-parse HEAD)
source_dir=$(mktemp -d "${TMPDIR%/*}/role-proof-source.XXXXXXXX")
git -C "$root" worktree add --detach "$source_dir" "$subject"
trap 'git -C "$root" worktree remove "$source_dir"' EXIT

kit=$TMPDIR/kit
mkdir "$kit"
go -C "$source_dir/packages/daemon" build -p 5 -o "$kit/legion" ./cmd/legion
if [ -d "$source_dir/packages/daemon/cmd/legiond" ]; then
  go -C "$source_dir/packages/daemon" build -p 5 -o "$kit/legiond" ./cmd/legiond
fi
go -C "$source_dir/packages/envoy" build -p 5 -tags testhooks -o "$kit/envoy-dispatch" ./cmd/dispatch
go -C "$source_dir/packages/envoy" build -p 5 -o "$kit/envoy-listener" ./cmd/listener
go -C "$source_dir/packages/envoy" build -p 5 -o "$kit/dev-oidc-issuer" ./cmd/dev-oidc-issuer
go -C "$source_dir/packages/envoy" build -p 5 -o "$kit/loopbackhost" ./internal/testnats/cmd/loopbackhost
bash "$source_dir/scripts/e2e/lib/built-from.sh" "$source_dir" "$kit"/* >"$TMPDIR/build-info.txt"

(cd "$source_dir" && bun install --frozen-lockfile)
bun_version=$(bun --version)
[ "$bun_version" = "$(tr -d '[:space:]' <"$source_dir/.bun-version")" ]
for package in pi-envoy pi-legion; do
  tarball=$(bash "$source_dir/scripts/e2e/lib/pack-plugin.sh" "$package" "$TMPDIR/pack-$package")
  mv -- "$tarball" "$kit/$package.tgz"
  hash=$(sha256sum "$kit/$package.tgz" | cut -d' ' -f1)
  printf '%s sha256 %s, source %s, Bun %s\n' "$package.tgz" "$hash" "$subject" "$bun_version"
done >"$TMPDIR/plugin-info.txt"
printf '%s\n' subject-kit >>"$LEGION_E2E_CASE_RECEIPTS"
