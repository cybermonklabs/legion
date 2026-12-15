#!/bin/sh
# go-build-module.sh <module> <version> <package> <out>: `go install <package>@<version>`, where
# <module> is the module that provides <package>, with the binary moved to <out>.
# Before it builds, go install reads <module>'s list of versions from the module proxy and loads
# the newest one's go.mod, to report a deprecation or a retraction; while a release is on the proxy
# and not yet in the checksum database, that load fails and so does the install. So the first proxy
# here is a directory that lists <version> alone for <module> and answers for that version's .info,
# which Go asks the proxy that listed it for: Go takes the list from the first proxy that has one,
# every other request falls through to the caller's proxies, and the checksum database checks
# every module as before. The caller's GOFLAGS, CGO_ENABLED, GOOS and GOARCH reach the install.
set -eu
[ "$#" -eq 4 ] || { echo "usage: go-build-module.sh <module> <version> <package> <out>" >&2; exit 2; }
module=$1 version=$2 package=$3 out=$4
case $package in
  "$module" | "$module"/*) ;;
  *) echo "go-build-module.sh: $package is no package of $module" >&2; exit 2 ;;
esac
case $out in /*) ;; *) out=$PWD/$out ;; esac
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# A module path's and a version's capital letters are written as ! and the lower-case letter, as
# the proxy protocol and the module cache escape them.
escape() { printf '%s\n' "$1" | awk '{ out = ""; for (i = 1; i <= length($0); i++) { c = substr($0, i, 1); out = out (c ~ /[A-Z]/ ? "!" tolower(c) : c) } print out }'; }
escaped=$(escape "$module")
info=$(escape "$version").info
mkdir -p "$work/proxy/$escaped/@v" "$work/bin"
printf '%s\n' "$version" >"$work/proxy/$escaped/@v/list"
printf '{"Version":"%s"}\n' "$version" >"$work/proxy/$escaped/@v/$info"
# The toolchain's own go, under its own GOROOT: a version manager's shim for go can set a GOBIN of
# its own in place of this one.
goroot=$(cd / && GOWORK=off go env GOROOT)
go() { (cd / && GOWORK=off GOROOT="$goroot" "$goroot/bin/go" "$@"); }
# Go keeps the .info it took from the first proxy in its module cache, with the zero time, which no
# real proxy answers, also when the install fails. On every exit, where the cache holds that one,
# it is removed: a later go command then fetches the real one, and a module path that names no
# module, such as a package's, is not left standing in the cache as one.
cached=$(go env GOMODCACHE)/cache/download/$escaped/@v/$info
forget_info() {
  if [ -f "$cached" ] && [ "$(cat -- "$cached")" = "{\"Version\":\"$version\",\"Time\":\"0001-01-01T00:00:00Z\"}" ]; then
    rm -f -- "$cached"
  fi
}
trap 'forget_info; rm -rf "$work"' EXIT
proxy=$(go env GOPROXY)
GOPROXY="file://$work/proxy,$proxy" GOBIN="$work/bin" go install "$package@$version"
set -- "$work/bin"/*
[ "$#" -eq 1 ] && [ -f "$1" ] || { echo "go-build-module.sh: go install of $package@$version left no one binary" >&2; exit 1; }
mkdir -p -- "$(dirname -- "$out")"
mv -f -- "$1" "$out"
