#!/usr/bin/env bash
set -euo pipefail
root=$(git rev-parse --show-toplevel)
here=$root/packages/envoy/loadtest/testdata/fillcompat
out=${1:-${TEST_UNDECLARED_OUTPUTS_DIR:-/work/fillcompat}}
shift || true
commits=("$@")
if [ ${#commits[@]} = 0 ]; then
  commits=(084016198370407558ea2867f7446afc1e1ef30c e157848fbdab76c5e3c27bbeb62c901f55885b35)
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
  (cd "$tree/packages/envoy" && GOWORK=off CGO_ENABLED=0 go build -trimpath -buildvcs=false -o "$work/generate-$short" ./cmd/loadtest-fill-fixture)
  "$work/generate-$short" -commit "$commit" -seed "$here/seed.sql" -out "$out/$short"
  git worktree remove --force "$tree"
done
printf 'target-own fixtures: %s\n' "$out"
