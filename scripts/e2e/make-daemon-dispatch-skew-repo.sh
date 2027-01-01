#!/usr/bin/env bash
set -euo pipefail

fail() { printf 'make-daemon-dispatch-skew-repo: %s\n' "$*" >&2; exit 1; }
(($# == 10)) || fail "usage: $0 <git> <tar> <import> <daemon-pack> <daemon-commit> <daemon-tree> <dispatch-pack> <dispatch-commit> <dispatch-tree> <output-directory>"
absolute() { if [[ $1 == /* ]]; then printf '%s\n' "$1"; else printf '%s/%s\n' "$PWD" "$1"; fi; }
git=$(absolute "$1") tar=$(absolute "$2") import=$(absolute "$3") out=$(absolute "${10}")
kinds=(daemon dispatch)
packs=("$(absolute "$4")" "$(absolute "$7")") commits=("$5" "$8") trees=("$6" "$9")
for id in "${commits[@]}" "${trees[@]}"; do
  [[ $id =~ ^[0-9a-f]{40}$ ]] || fail "the pinned ID '$id' is not 40 hex digits"
done
work=$out/.work
outputs=("$out/shallow" "$out/daemon.tar" "$out/dispatch.tar" "$out/record")

if [[ -e $out/objects || -L $out/objects ]]; then
  [[ -d $out/objects && -z $(ls -A "$out/objects") ]] || fail "the output $out/objects is not an empty directory"
fi
chmod -R u+w -- "$work" 2>/dev/null || true
rm -rf -- "$work" "${outputs[@]}"
trap 'status=$?; chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"; if ((status)); then rm -rf -- "${outputs[@]}"; find "$out/objects" -mindepth 1 -delete 2>/dev/null; fi' EXIT
mkdir -p "$work/bin" "$work/tmp" "$out/objects"
ln -s "$git" "$work/bin/git"
mapfile -t inherited < <("$git" rev-parse --local-env-vars)
((${#inherited[@]} > 0)) || fail 'cannot list the Git repository variables'
unset "${inherited[@]}"
umask 022
export PATH="$work/bin:$PATH" LC_ALL=C TMPDIR="$work/tmp" TAR_OPTIONS=''
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0 GIT_NO_REPLACE_OBJECTS=1 GIT_NO_LAZY_FETCH=1

repo=$work/repo
git init -q --template= --object-format=sha1 "$repo" || fail 'cannot make a scratch repository'
printf 'skew repo\n' >"$work/record"
for i in 0 1; do
  bash "$import" "$repo" "${packs[i]}" "${commits[i]}" "${trees[i]}" >/dev/null ||
    fail "cannot import the ${kinds[i]} pack ${packs[i]} at commit ${commits[i]} tree ${trees[i]}"
done
for i in 0 1; do
  kind=${kinds[i]} commit=${commits[i]} checkout=$work/${kinds[i]}
  git -C "$repo" -c core.hooksPath=/dev/null worktree add --quiet --detach "$checkout" "$commit" ||
    fail "cannot check out $commit"
  files=$(git -C "$repo" ls-tree -r --name-only "$commit" | wc -l) || fail "cannot list the files of $commit"
  ((files > 0)) || fail "$commit lists no file"
  (cd "$checkout" && find . -mindepth 1 -path ./.git -prune -o -print0 | sort -z |
    "$tar" --null --no-recursion -T - --format=gnu --mtime=@0 --owner=0 --group=0 --numeric-owner -cf "$work/$kind.tar") ||
    fail "cannot archive the checkout of $commit"
  archived=$("$tar" -tvf "$work/$kind.tar" | awk '$1 !~ /^d/ {n++} END {print n + 0}') || fail "cannot list $kind.tar"
  ((archived == files)) || fail "$kind.tar holds $archived files and links, but $commit lists $files"
  printf '%s commit %s tree %s files %s\n' "$kind" "$commit" "${trees[i]}" "$files" >>"$work/record"
done
cp -R -- "$repo/.git/objects/." "$out/objects/" || fail "cannot copy the objects of the scratch repository to $out/objects"
check=$work/check
git init -q --template= --object-format=sha1 "$check" || fail 'cannot make a repository to check the objects'
mkdir -p "$check/.git/objects/info"
printf '%s\n' "$out/objects" >"$check/.git/objects/info/alternates"
cp -- "$repo/.git/shallow" "$check/.git/shallow" || fail 'the scratch repository has no shallow file'
for i in 0 1; do
  [[ $(git -C "$check" rev-parse --verify --quiet "${commits[i]}^{tree}") == "${trees[i]}" ]] ||
    fail "$out/objects does not give ${commits[i]} the root tree ${trees[i]}"
  git -C "$check" rev-list --objects --missing=print "${commits[i]}" | awk '/^\?/ {missing = 1} END {exit missing}' ||
    fail "$out/objects lacks an object of ${commits[i]}"
done
cp -- "$repo/.git/shallow" "$out/shallow"
mv -- "$work/daemon.tar" "$out/daemon.tar"
mv -- "$work/dispatch.tar" "$out/dispatch.tar"
mv -- "$work/record" "$out/record"
cat -- "$out/record"
