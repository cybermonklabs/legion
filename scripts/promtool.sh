#!/usr/bin/env bash
set -euo pipefail

PROMETHEUS_VERSION=3.16.0

if [[ $(uname -s) != Linux ]]; then
  printf 'promtool: unsupported operating system: %s\n' "$(uname -s)" >&2
  exit 2
fi
case $(uname -m) in
  x86_64|amd64)
    arch=amd64
    sha256=68727009472a2c02e1ff7f062fd5b3e637285bffc8fc2d340c76fb449d6e0f34
    ;;
  aarch64|arm64)
    arch=arm64
    sha256=fd8571b8162f4020232d886f17340bcf92e1722985ae3b4c1d096157826c0fbe
    ;;
  *)
    printf 'promtool: unsupported architecture: %s\n' "$(uname -m)" >&2
    exit 2
    ;;
esac

cache=${TMPDIR:-/tmp}/legion-promtool-${PROMETHEUS_VERSION}
name=prometheus-${PROMETHEUS_VERSION}.linux-${arch}
archive=${cache}/${name}.tar.gz
mkdir -p "$cache"
tmp_archive=$(mktemp "${cache}/archive.XXXXXXXX")
tmp_binary=$(mktemp "${cache}/promtool.XXXXXXXX")
trap 'rm -f -- "$tmp_archive" "$tmp_binary"' EXIT

if [[ ! -f $archive ]]; then
  curl -fsSL "https://github.com/prometheus/prometheus/releases/download/v${PROMETHEUS_VERSION}/${name}.tar.gz" -o "$tmp_archive"
  printf '%s  %s\n' "$sha256" "$tmp_archive" | sha256sum -c --status
  mv -f -- "$tmp_archive" "$archive"
fi
# Verify cached archives too, and extract the executable again on every invocation.
printf '%s  %s\n' "$sha256" "$archive" | sha256sum -c --status
tar -xOzf "$archive" "${name}/promtool" > "$tmp_binary"
chmod 755 "$tmp_binary"
mv -f -- "$tmp_binary" "${cache}/promtool-${arch}"
rm -f -- "$tmp_archive"
trap - EXIT
exec "${cache}/promtool-${arch}" "$@"
