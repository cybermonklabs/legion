# shellcheck shell=bash

# install_pinned_toolchain DIR installs the Go and Bun that the tree in the current directory pins:
# Go is the release of ARG GO_VERSION in packages/daemon/docker/worker.Dockerfile, checked against
# ARG GO_SHA256 there, in DIR/go; Bun is the release of .bun-version, checked against the
# bun-linux-x64 row of .github/ci-tools.yaml through .github/scripts/ci-tools.sh, in DIR/bin with
# bunx beside it. It prints {go, go_sha256, bun, bun_sha256} as one line of JSON, and fails,
# naming what failed, when the tree pins no release or a download does not match its digest.
# Each command checks its own status, so it fails in any calling context, such as the left side
# of `||`, where bash ignores set -e.
install_pinned_toolchain() (
  dir=$1 dockerfile=packages/daemon/docker/worker.Dockerfile
  fail() { echo "$*" >&2; exit 1; }
  go_version=$(awk -F= '$1 == "ARG GO_VERSION" { print $2; exit }' "$dockerfile") || fail "cannot read $dockerfile"
  go_sha256=$(awk -F= '$1 == "ARG GO_SHA256" { print $2; exit }' "$dockerfile") || fail "cannot read $dockerfile"
  [[ $go_version =~ ^[0-9]+\.[0-9]+(\.[0-9]+)?$ && $go_sha256 =~ ^[0-9a-f]{64}$ ]] ||
    fail "$dockerfile pins no ARG GO_VERSION and ARG GO_SHA256: [$go_version] [$go_sha256]"
  bun_version=$(tr -d '[:space:]' <.bun-version) || fail 'cannot read .bun-version'
  # shellcheck source=/dev/null
  . .github/scripts/ci-tools.sh || fail 'cannot load .github/scripts/ci-tools.sh'
  bun_row_version=$(ci_tools_field bun-linux-x64 version) || fail "cannot read the bun-linux-x64 row's version"
  [ "$bun_row_version" = "$bun_version" ] ||
    fail ".github/ci-tools.yaml's bun-linux-x64 row pins Bun [$bun_row_version], not .bun-version's $bun_version"
  mkdir -p "$dir/bin" || fail "cannot make $dir/bin"
  curl -fsSL --retry 3 -o "$dir/go.tgz" "https://go.dev/dl/go${go_version}.linux-amd64.tar.gz" ||
    fail "cannot download Go $go_version"
  echo "$go_sha256  $dir/go.tgz" | sha256sum -c - >&2 || fail "the download of Go $go_version does not match ARG GO_SHA256 $go_sha256"
  tar -C "$dir" -xzf "$dir/go.tgz" || fail "cannot extract Go $go_version"
  rm -f "$dir/go.tgz" || fail "cannot remove $dir/go.tgz"
  curl -fsSL --retry 3 -o "$dir/bun.zip" "https://github.com/oven-sh/bun/releases/download/bun-v${bun_version}/bun-linux-x64.zip" ||
    fail "cannot download Bun $bun_version"
  unzip -q -o "$dir/bun.zip" -d "$dir" || fail "cannot extract Bun $bun_version"
  bun_source=$(ci_tools_source_name bun-linux-x64 primary) || fail "cannot read the bun-linux-x64 row's source"
  ci_tools_verify bun-linux-x64 "$dir/bun-linux-x64/bun" "$bun_source" >&2 ||
    fail "the download of Bun $bun_version does not match the bun-linux-x64 row"
  mv "$dir/bun-linux-x64/bun" "$dir/bin/bun" || fail "cannot install Bun in $dir/bin"
  ln -sf bun "$dir/bin/bunx" || fail "cannot link bunx in $dir/bin"
  rm -rf "$dir/bun.zip" "$dir/bun-linux-x64" || fail "cannot remove the Bun download"
  bun_sha256=$(ci_tools_digest bun-linux-x64) || fail "cannot read the bun-linux-x64 row's digest"
  jq -cn --arg go "$go_version" --arg go_sha256 "$go_sha256" --arg bun "$bun_version" --arg bun_sha256 "$bun_sha256" \
    '{go:$go, go_sha256:$go_sha256, bun:$bun, bun_sha256:$bun_sha256}' || fail 'cannot write the toolchain record'
)
