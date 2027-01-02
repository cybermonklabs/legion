#!/usr/bin/env bash
set -euo pipefail

fail() { printf 'fetch-daemon-dispatch-skew-pack: %s\n' "$*" >&2; exit 1; }
(($# == 14)) || fail "usage: $0 <seconds of one try> <remote> <commit> <tree> <git> <tar> <go> <make-pack> <module-files> <import> <downloader> <pinned> <archiver> <output-directory>"
try_limit=$1 remote=$2 commit=$3 tree=$4
[[ $try_limit =~ ^[1-9][0-9]*$ ]] || fail "the limit of one try '$try_limit' is not a whole number of seconds"
[[ $commit =~ ^[0-9a-f]{40}$ && $tree =~ ^[0-9a-f]{40}$ ]] || fail "the pinned commit '$commit' and tree '$tree' are not both 40 hex digits"
absolute() { if [[ $1 == /* ]]; then printf '%s\n' "$1"; else printf '%s/%s\n' "$PWD" "$1"; fi; }
git=$(absolute "$5") tar=$(absolute "$6") go=$(absolute "$7") make_pack=$(absolute "$8") module_files=$(absolute "$9")
import=$(absolute "${10}") downloader=$(absolute "${11}") pinned=$(absolute "${12}") archiver=$(absolute "${13}")
out=$(absolute "${14}")
wait_seconds=${SKEW_PACK_RETRY_WAIT:-5}
[[ $wait_seconds =~ ^[0-9]+$ ]] || fail "SKEW_PACK_RETRY_WAIT '$wait_seconds' is not a whole number of seconds"
work=$out.work

chmod -R u+w -- "$work" 2>/dev/null || true
rm -rf -- "$work"
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/home" "$work/tmp" "$work/stage" "$out"
ln -s "$git" "$work/bin/git"
ln -s "$tar" "$work/bin/tar"
mapfile -t inherited < <("$git" rev-parse --local-env-vars)
((${#inherited[@]} > 0)) || fail 'cannot list the Git repository variables'
unset "${inherited[@]}"
export PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" LC_ALL=C
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0 GIT_NO_REPLACE_OBJECTS=1

fetched=$work/fetched
for try in 1 2 3; do
  rm -rf -- "$fetched"
  git init -q --bare --template= --object-format=sha1 "$fetched" || fail 'cannot make a scratch repository'
  began=$SECONDS status=0
  timeout --kill-after=30s "$try_limit" git -C "$fetched" fetch -q --depth=1 --no-tags --no-write-fetch-head -- "$remote" "$commit" || status=$?
  ((status)) || break
  if ((status == 124 || status == 137)); then cause="its limit is $try_limit s"; else cause="exit $status"; fi
  printf 'fetch-daemon-dispatch-skew-pack: try %s of 3 to fetch %s from %s ended after %s s (%s)\n' "$try" "$commit" "$remote" "$((SECONDS - began))" "$cause" >&2
  ((try < 3)) || fail "cannot fetch $commit from $remote in 3 tries"
  sleep "$((try * wait_seconds))"
done
[[ $(git -C "$fetched" cat-file -t "$commit" 2>/dev/null) == commit ]] || fail "$remote gave no commit $commit"
actual=$(git -C "$fetched" rev-parse --verify "$commit^{tree}") || fail "cannot read the root tree of $commit"
[[ $actual == "$tree" ]] || fail "$commit has root tree $actual, not the pinned $tree"
bash "$make_pack" "$fetched" "$commit" "$work/pack" >/dev/null || fail "cannot write the pack of $commit"
rm -rf -- "$fetched"

files=$(bash "$module_files" "$work/pack" "$commit" "$tree" "$work/stage/input" "$go" "$import") ||
  fail "cannot read the module files of $commit"
[[ $files == "$commit $tree" ]] || fail "the module files came from '$files', not commit $commit tree $tree"
bash "$downloader" "$go" "$pinned" "$work/stage/input" "$work/stage/files" "skew pack $commit" ||
  fail "cannot download the Go modules that $commit pins"
rm -rf -- "$work/stage/input"
bash "$archiver" "$work/stage" || fail "cannot archive the Go modules of $commit"

mv -- "$work/pack" "$out/pack"
mv -- "$work/stage/files.tar" "$out/files.tar"
printf '%s %s\n' "$commit" "$tree" >"$out/commit"
