# shellcheck shell=bash

# install_pinned_toolchain DIR installs the Go and Bun that the tree in the current directory pins:
# Go is the release of ARG GO_VERSION in packages/daemon/docker/worker.Dockerfile, checked against
# ARG GO_SHA256 there, in DIR/go; Bun is the release of .bun-version, checked against the
# bun-linux-x64 row of .github/ci-tools.yaml through .github/scripts/ci-tools.sh, in DIR/bin with
# bunx beside it. It prints {go, go_sha256, bun, bun_sha256} as one line of JSON, and fails,
# naming the file, when the tree pins no release or a download does not match its digest.
install_pinned_toolchain() (
  set -euo pipefail
  dir=$1 dockerfile=packages/daemon/docker/worker.Dockerfile
  go_version=$(awk -F= '$1 == "ARG GO_VERSION" { print $2; exit }' "$dockerfile")
  go_sha256=$(awk -F= '$1 == "ARG GO_SHA256" { print $2; exit }' "$dockerfile")
  if ! [[ $go_version =~ ^[0-9]+\.[0-9]+(\.[0-9]+)?$ && $go_sha256 =~ ^[0-9a-f]{64}$ ]]; then
    echo "$dockerfile pins no ARG GO_VERSION and ARG GO_SHA256: [$go_version] [$go_sha256]" >&2
    exit 1
  fi
  bun_version=$(tr -d '[:space:]' <.bun-version)
  # shellcheck source=/dev/null
  . .github/scripts/ci-tools.sh
  bun_row_version=$(ci_tools_field bun-linux-x64 version)
  if [ "$bun_row_version" != "$bun_version" ]; then
    echo ".github/ci-tools.yaml's bun-linux-x64 row pins Bun [$bun_row_version], not .bun-version's $bun_version" >&2
    exit 1
  fi
  mkdir -p "$dir/bin"
  curl -fsSL --retry 3 -o "$dir/go.tgz" "https://go.dev/dl/go${go_version}.linux-amd64.tar.gz"
  echo "$go_sha256  $dir/go.tgz" | sha256sum -c - >&2
  tar -C "$dir" -xzf "$dir/go.tgz"
  rm -f "$dir/go.tgz"
  curl -fsSL --retry 3 -o "$dir/bun.zip" "https://github.com/oven-sh/bun/releases/download/bun-v${bun_version}/bun-linux-x64.zip"
  unzip -q -o "$dir/bun.zip" -d "$dir"
  ci_tools_verify bun-linux-x64 "$dir/bun-linux-x64/bun" "$(ci_tools_source_name bun-linux-x64 primary)" >&2
  mv "$dir/bun-linux-x64/bun" "$dir/bin/bun"
  ln -sf bun "$dir/bin/bunx"
  rm -rf "$dir/bun.zip" "$dir/bun-linux-x64"
  jq -cn --arg go "$go_version" --arg go_sha256 "$go_sha256" --arg bun "$bun_version" \
    --arg bun_sha256 "$(ci_tools_digest bun-linux-x64)" '{go:$go, go_sha256:$go_sha256, bun:$bun, bun_sha256:$bun_sha256}'
)
