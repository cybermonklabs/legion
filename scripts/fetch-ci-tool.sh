#!/usr/bin/env bash
set -euo pipefail

[ "$#" -eq 2 ] || { echo "usage: fetch-ci-tool.sh <tool> <out>" >&2; exit 2; }
tool=$1 out=$2
system=$(uname -s)
machine=$(uname -m)
if [ "$system" != Linux ]; then
  echo "fetch-ci-tool.sh: .github/ci-tools.yaml pins Linux builds alone, and this is a $system $machine machine; install $tool on it yourself" >&2
  exit 1
fi
case "$tool:$machine" in
  bazelisk:x86_64) row=bazelisk arch=amd64 ;;
  bazelisk:aarch64) row=bazelisk-aarch64 arch=arm64 ;;
  bazel-remote:x86_64) row=bazel-remote arch=amd64 ;;
  bazel-remote:aarch64) row=bazel-remote-aarch64 arch=arm64 ;;
  changie:x86_64) row=changie arch=amd64 ;;
  changie:aarch64) row=changie-aarch64 arch=arm64 ;;
  helm:x86_64) row=helm arch=amd64 ;;
  helm:aarch64) row=helm-aarch64 arch=arm64 ;;
  nats-server:x86_64) row=nats-server arch=amd64 ;;
  nats-server:aarch64) row=nats-server-aarch64 arch=arm64 ;;
  natscli:x86_64) row=natscli arch=amd64 ;;
  natscli:aarch64) row=natscli-aarch64 arch=arm64 ;;
  prometheus-nats-exporter:x86_64) row=prometheus-nats-exporter arch=x86_64 ;;
  prometheus-nats-exporter:aarch64) row=prometheus-nats-exporter-aarch64 arch=arm64 ;;
  shfmt:x86_64) row=shfmt arch=amd64 ;;
  shfmt:aarch64) row=shfmt-aarch64 arch=arm64 ;;
  *)
    echo "fetch-ci-tool.sh: this file names no row of .github/ci-tools.yaml for $tool on a $system $machine machine" >&2
    exit 1
    ;;
esac

# shellcheck source=.github/scripts/ci-tools.sh
. "$(dirname "${BASH_SOURCE[0]}")/../.github/scripts/ci-tools.sh"
version=$(ci_tools_field "$row" version)
[ -n "$version" ] || { echo "fetch-ci-tool.sh: the $row row of .github/ci-tools.yaml names no version" >&2; exit 1; }
case $tool in
  bazelisk | bazel-remote | shfmt) member='' ;;
  changie | prometheus-nats-exporter) member=$tool ;;
  helm) member=linux-$arch/helm ;;
  nats-server) member=nats-server-v$version-linux-$arch/nats-server ;;
  natscli) member=nats-$version-linux-$arch/nats ;;
esac

mkdir -p -- "$(dirname -- "$out")"
scratch=$(mktemp -d "$(dirname -- "$out")/.fetch-ci-tool.XXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
ci_tools_fetch "$row" "$scratch/asset" >&2 ||
  { echo "fetch-ci-tool.sh: $tool $version, the $row row of .github/ci-tools.yaml, could not be fetched (above)" >&2; exit 1; }
if [ -z "$member" ]; then
  mv -- "$scratch/asset" "$scratch/tool"
else
  ci_tools_extract "$scratch/asset" "$member" "$scratch/tool" "$(ci_tools_field "$row" primary)" >&2 ||
    { echo "fetch-ci-tool.sh: the $row row's archive gave up no $member (above)" >&2; exit 1; }
fi
chmod +x -- "$scratch/tool"
mv -f -- "$scratch/tool" "$out"
echo "fetch-ci-tool.sh: $tool $version, the $row row of .github/ci-tools.yaml, at $out" >&2
