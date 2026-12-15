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
# A module path's capital letters are written as ! and the lower-case letter, as the proxy protocol
# escapes them.
escaped=$(printf '%s\n' "$module" | awk '{ out = ""; for (i = 1; i <= length($0); i++) { c = substr($0, i, 1); out = out (c ~ /[A-Z]/ ? "!" tolower(c) : c) } print out }')
mkdir -p "$work/proxy/$escaped/@v" "$work/bin"
printf '%s\n' "$version" >"$work/proxy/$escaped/@v/list"
printf '{"Version":"%s"}\n' "$version" >"$work/proxy/$escaped/@v/$version.info"
proxy=$(cd / && GOWORK=off go env GOPROXY)
(cd / && GOWORK=off GOPROXY="file://$work/proxy,$proxy" GOBIN="$work/bin" go install "$package@$version")
set -- "$work/bin"/*
[ "$#" -eq 1 ] && [ -f "$1" ] || { echo "go-build-module.sh: go install of $package@$version left no one binary" >&2; exit 1; }
mv -f -- "$1" "$out"
