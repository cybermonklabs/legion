#!/usr/bin/env bash
set -euo pipefail

fail() { printf 'daemon-dispatch-skew-build: %s\n' "$*" >&2; exit 1; }
(($# == 15)) || fail "usage: $0 <daemon|dispatch> <commit> <tree> <pack> <files.tar> <commit-file> <go> <git> <tar> <import> <cc> <zig> <zig-cache> <binary> <record>"
kind=$1 commit=$2 tree=$3
[[ $kind == daemon || $kind == dispatch ]] || fail "the kind '$kind' is neither daemon nor dispatch"
[[ $commit =~ ^[0-9a-f]{40}$ && $tree =~ ^[0-9a-f]{40}$ ]] || fail "the pinned commit '$commit' and tree '$tree' are not both 40 hex digits"
absolute() { if [[ $1 == /* ]]; then printf '%s\n' "$1"; else printf '%s/%s\n' "$PWD" "$1"; fi; }
pack=$(absolute "$4") archive=$(absolute "$5") made=$(absolute "$6") git=$(absolute "$8") tar=$(absolute "$9")
import=$(absolute "${10}") cc=$(absolute "${11}") zig=$(absolute "${12}") zig_cache=$(absolute "${13}")
binary=$(absolute "${14}") record=$(absolute "${15}")
go=$(readlink -f "$7") || fail "cannot resolve the go command $7"
[[ -x $go && ${go##*/} == go ]] || fail "the go command '$7' is not an executable file named go"
work=$binary.work

chmod -R u+w -- "$work" 2>/dev/null || true
rm -rf -- "$work"
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/home" "$work/tmp" "$work/modules" "$work/out" "${binary%/*}" "${record%/*}"
ln -s "$git" "$work/bin/git"
mapfile -t inherited < <("$git" rev-parse --local-env-vars)
((${#inherited[@]} > 0)) || fail 'cannot list the Git repository variables'
unset "${inherited[@]}"
export PATH="$work/bin:$PATH" LC_ALL=C
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0 GIT_NO_REPLACE_OBJECTS=1

read -r from 2>/dev/null <"$made" || fail "cannot read $made, the commit of the Go modules in $archive"
[[ $from == "$commit $tree" ]] || fail "the Go modules in $archive come from '$from', not from commit $commit tree $tree"
"$tar" -xf "$archive" -C "$work/modules" || fail "cannot unpack the Go modules of $commit from $archive"
zips=$(find "$work/modules" -type f -name '*.zip' | wc -l) || fail "cannot count the module zips of $commit"
((zips > 0)) || fail "$archive, the Go modules of $commit, holds no module zip"
git init -q --template= --object-format=sha1 "$work/repo" || fail 'cannot make a scratch repository'
bash "$import" "$work/repo" "$pack" "$commit" "$tree" >/dev/null || fail "cannot import $pack at commit $commit tree $tree"
git -C "$work/repo" worktree add --quiet --detach "$work/src" "$commit" || fail "cannot check out $commit"

proxy=$work/modules
export HOME="$work/home" TMPDIR="$work/tmp" GOROOT="${go%/bin/go}"
export GOMODCACHE="$work/modcache" GOCACHE="$work/cache" GOPATH="$work/path"
export GOPROXY="file://$proxy" GOSUMDB=off GONOSUMDB='' GONOPROXY='' GOPRIVATE='' GOINSECURE=''
export GOENV=off GOTOOLCHAIN=local GOFLAGS='-modcacherw -mod=readonly -trimpath' GOWORK=''
export XDG_CONFIG_HOME="$HOME/.config"
mkdir -p "$XDG_CONFIG_HOME/go/telemetry"
echo off >"$XDG_CONFIG_HOME/go/telemetry/mode"
ln -sf "$cc" "$work/bin/zig-cc.sh"
mkdir "$work/zig-cache"
cp -RL -- "$zig_cache" "$work/zig-cache/global"
chmod -R u+w -- "$work/zig-cache/global"
export CC=zig-cc.sh CGO_CFLAGS="-O2 -g0" CGO_ENABLED=1 LEGION_ZIG="$zig" TEST_TMPDIR="$work"

if [[ $kind == daemon ]]; then
  name=daemon.test module=packages/daemon
  stamp=()
  if [[ -f $work/src/packages/envoy/scripts/nats-server-stamp.sh ]]; then
    flags=$("$work/src/packages/envoy/scripts/nats-server-stamp.sh") || fail 'cannot read the NATS server stamp flags'
    read -ra stamp <<<"$flags"
  fi
  args=(test -c -race "${stamp[@]}" -o "$work/out/$name" ./internal/daemon)
else
  name=dispatch module=packages/envoy pkg=./cmd/dispatchd
  [[ -d $work/src/packages/envoy/cmd/dispatchd ]] || pkg=./cmd/dispatch
  args=(build -tags testhooks -o "$work/out/$name" "$pkg")
fi
shown=${args[*]/"$work/out/"/}
(cd "$work/src/$module" && "$go" "${args[@]}") || fail "go $shown in $module at $commit exited $?"

changed=$(git -C "$work/src" status --porcelain --untracked-files=all --ignored=matching -- '*.sum') ||
  fail "cannot read the sums files of $commit"
if [[ -n $changed ]]; then
  printf 'daemon-dispatch-skew-build: the build changed these sums files, so it read a module that commit %s does not pin:\n%s\n' "$commit" "$changed" >&2
  exit 3
fi

version=$("$go" version) || fail 'cannot read the go version'
platform=$("$go" env GOOS GOARCH) || fail 'cannot read GOOS and GOARCH'
info=$("$go" version -m "$work/out/$name") || fail "cannot read the build information of $name"
builds=$(awk -F '\t' '$2 == "build" {sub(/^\tbuild\t/, ""); print "build " $0}' <<<"$info")
if [[ $kind == dispatch ]]; then
  grep -Eqx 'build -tags=([^,]*,)*testhooks(,[^,]*)*' <<<"$builds" || fail "$name was built without the tag testhooks: $builds"
  grep -Fqx "build vcs.revision=$commit" <<<"$builds" || fail "$name holds no vcs.revision=$commit: $builds"
fi
sum=$(sha256sum "$work/out/$name") || fail "cannot hash $name"
{
  printf 'skew build %s\ncommit %s tree %s\n%s\n' "$kind" "$commit" "$tree" "$version"
  printf 'env GOOS=%s GOARCH=%s CGO_ENABLED=%s CC=%s GOFLAGS=%s\n' "${platform%%$'\n'*}" "${platform#*$'\n'}" "$CGO_ENABLED" "$CC" "$GOFLAGS"
  printf 'command go %s in %s\nsums unchanged\n' "$shown" "$module"
  [[ -z $builds ]] || printf '%s\n' "$builds"
  printf 'sha256 %s\n' "${sum%% *}"
} >"$work/record"
mv -- "$work/out/$name" "$binary"
mv -- "$work/record" "$record"
