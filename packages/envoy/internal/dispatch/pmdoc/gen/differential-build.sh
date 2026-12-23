#!/usr/bin/env bash
# The action of differential.bzl's pmdoc_differential_head and pmdoc_differential_base: pmdoc's
# test binary, `go test -c` of internal/dispatch/pmdoc, built from one tree of packages/envoy as
# gen/differential.sh's build() builds a revision with the host go.
#
# Usage (the rules write it):
#   differential-build.sh head <go> <proxy> <manifest> <output> <paths>
#   differential-build.sh base <go> <proxy or -> <archive or -> <output dir> <state> <reading>
# <go> is the rules_go SDK's go; <proxy> a go_module_proxy that holds the tree's modules.
# head: the tree is <manifest>, a line `<file>\t<path in packages/envoy>` for each of its files;
#   <output> is the binary. <paths> is the paths file of the change_base repository the next base
#   is read from (pmdoc_base): the build fails where a package of the tree lies below none of its
#   paths, since that base would then not hold a package its test imports.
# base: the tree is <archive>, pmdoc_base's files.tar (bazel/change-base-archive.sh), whose entries
#   are at their paths from the repository's root. <output dir> gets `state`, a copy of <state>, the
#   change base's state (base, none or unset), and under base `pmdoc.test`, built with <reading>
#   (the head's differential_test.go) in place of the base's and with no
#   differential_gate_test.go, as differential.sh builds a base. Under none or unset there is no
#   archive and nothing is built.
#
# Go builds the module alone (GOWORK=off), with a HOME, a build cache and a module cache of the
# action's own, and reads every module from the declared tree (GOPROXY=file://, GOSUMDB off: go.sum
# pins each): no step reaches the network. The build takes -trimpath, so the scratch path is not in
# the binary, -buildvcs=false, as the tree holds no repository, and runs without cgo, so no
# undeclared host compiler or libc takes part.
set -euo pipefail

side=$1 go=$PWD/$2 proxy=$3 tree=$4 output=$PWD/$5
shift 5
case $side in
  head) paths=$1 ;;
  base) state=$1 reading=$2 ;;
  *) echo "differential-build.sh: the side is head or base, not '$side'" >&2; exit 2 ;;
esac

if [ "$side" = base ]; then
  mkdir -p "$output"
  cp "$state" "$output/state"
  read -r fact < "$state"
  if [ "$fact" != base ]; then
    if [ "$tree" != - ]; then
      echo "differential-build.sh: the change base's state is '$fact', and the repository holds an archive of its files" >&2
      exit 1
    fi
    exit 0
  fi
  if [ "$tree" = - ] || [ "$proxy" = - ]; then
    echo "differential-build.sh: the change base's state is base, and the repository holds no archive of its files" >&2
    exit 1
  fi
  output=$output/pmdoc.test
fi

work=$(mktemp -d "$PWD/pmdoc-differential-build.XXXXXX")
# Go's module cache is read-only unless -modcacherw; rm needs the write bit throughout.
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/root/packages/envoy" "$work/home" "$work/tmp"
if [ "$side" = head ]; then
  while IFS=$'\t' read -r file path; do
    mkdir -p "$work/root/packages/envoy/$(dirname "$path")"
    cp "$file" "$work/root/packages/envoy/$path"
  done < "$tree"
else
  tar -xf "$tree" -C "$work/root"
fi
chmod -R u+w "$work/root"
pmdoc=$work/root/packages/envoy/internal/dispatch/pmdoc

if [ "$side" = head ]; then
  # Each directory that holds a Go file of the tree, against the directories the paths name.
  missing=()
  while IFS= read -r directory; do
    below=0
    while IFS= read -r path; do
      if [[ $path == */ && "packages/envoy/$directory/" == "$path"* ]]; then below=1; fi
    done < "$paths"
    [ "$below" = 1 ] || missing+=("packages/envoy/$directory/")
  done < <(cut -f2 "$tree" | grep '\.go$' | xargs -r -n1 dirname | LC_ALL=C sort -u)
  if [ "${#missing[@]}" -gt 0 ]; then
    echo "differential-build.sh: pmdoc's test imports the packages in ${missing[*]}, which no path of the change_base pmdoc_base in MODULE.bazel holds; add each directory to its paths, so the change base this head becomes holds them" >&2
    exit 1
  fi
else
  cp "$PWD/$reading" "$pmdoc/differential_test.go"
  rm -f "$pmdoc/differential_gate_test.go"
fi

export HOME=$work/home
export TMPDIR=$work/tmp
export GOROOT=${go%/bin/go}
export CGO_ENABLED=0
export GOCACHE=$work/go-build
export GOMODCACHE=$work/go-mod
export GOPATH=$work/go
export GOFLAGS=-modcacherw
export GOTOOLCHAIN=local
export GOWORK=off
export GOPROXY=file://$PWD/$proxy
export GOSUMDB=off
export GONOSUMDB='' GONOPROXY='' GOPRIVATE='' GOINSECURE='' GOENV=off

if ! "$go" -C "$pmdoc" test -c -trimpath -buildvcs=false -o "$output" .; then
  if [ "$side" = base ]; then
    echo "differential-build.sh: go could not build pmdoc's test from the change base's files; where it names a package of the envoy module that the base does not contain, the base's test imports a package whose directory the change_base pmdoc_base in MODULE.bazel does not read: keep that directory in its paths while the base imports it" >&2
  fi
  exit 1
fi
