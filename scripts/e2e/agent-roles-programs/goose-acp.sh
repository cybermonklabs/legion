#!/usr/bin/env bash
set -euo pipefail
version=v1.64.0
sha256=982f0781e641b9b8acfce6e5678f3089ed86d19e45b9c3dd1445f599fd3ff0e3
[ $# = 1 ] || {
  echo "usage: $0 DIR: puts goose-acp $version of github.com/aaif-goose/goose into DIR and prints its path" >&2
  exit 2
}
mkdir -p "$1"
archive=$1/goose-acp-$version.tar.gz
curl -fsSL --retry 5 --retry-all-errors -o "$archive" \
  "https://github.com/aaif-goose/goose/releases/download/$version/goose-acp-x86_64-unknown-linux-gnu.tar.gz"
echo "$sha256  $archive" | sha256sum --check --quiet -
tar -xzf "$archive" -C "$1" goose-acp
rm "$archive"
realpath "$1/goose-acp"
