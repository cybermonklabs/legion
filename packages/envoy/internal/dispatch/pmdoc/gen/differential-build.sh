#!/usr/bin/env bash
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
sed -i '\#github.com/sjawhar/envoy/internal/dispatch #d' "$work/root/packages/envoy/go.mod"
pmdoc=$work/root/packages/envoy/internal/dispatch/pmdoc

if [ "$side" = head ]; then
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

if ! "$go" -C "$pmdoc" test -tags testhooks -c -trimpath -buildvcs=false -o "$output" .; then
  if [ "$side" = base ]; then
    echo "differential-build.sh: go could not build pmdoc's test from the change base's files; where it names a package of the envoy module that the base does not contain, the base's test imports a package whose directory the change_base pmdoc_base in MODULE.bazel does not read: keep that directory in its paths while the base imports it" >&2
  fi
  exit 1
fi
