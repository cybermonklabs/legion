#!/usr/bin/env bash
# base.sh <checkout> <commit> <change-base.sh> <out>: writes below <out>/files the files of the
# commit that the lists' test compares: each go_sleeps.txt of its tree outside a testdata directory,
# the seed and the repository's one list, sleeps.txt, each where the commit holds it. It lists the
# commit's tree from the checkout's objects, or from a fetch of the commit alone from the checkout's
# origin where the checkout lacks it, and reads the files with change-base.sh. base.bzl runs it at
# fetch time, so the test reads no git.
#
# Exit codes: 0 done, 1 a read that failed (its reason on stderr), 2 a usage error.
set -euo pipefail

if [ "$#" -ne 4 ]; then
  echo "usage: base.sh <checkout> <commit> <change-base.sh> <out>" >&2
  exit 2
fi
checkout=$1 commit=$2 reader=$3 out=$4
testsleep=packages/envoy/internal/lint/testsleep

fail() {
  echo "base.sh: $*" >&2
  exit 1
}

# A variable that points git at another store, work tree or index would read another repository.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
export GIT_TERMINAL_PROMPT=0 LC_ALL=C

[[ $commit =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] ||
  fail "$commit is not a full commit id"
store=(git -C "$checkout")
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
if ! git -C "$checkout" cat-file -e "$commit^{commit}" 2> /dev/null; then
  origin=$(git -C "$checkout" remote get-url origin) ||
    fail "the checkout lacks $commit and names no origin to fetch it from"
  git init -q --bare "$scratch/store"
  git -C "$scratch/store" remote add origin "$origin"
  store=(git -C "$checkout" --git-dir="$scratch/store")
  "${store[@]}" fetch -q --no-tags --depth=1 --filter=blob:none origin "$commit" ||
    fail "the checkout lacks $commit, and the fetch of it from $origin failed"
fi
"${store[@]}" ls-tree -r -z --name-only --full-tree "$commit" > "$scratch/listing" ||
  fail "could not list the files of $commit"
paths=()
while IFS= read -r -d '' file; do
  case /$file/ in
    */testdata/*) continue ;;
  esac
  [ "${file##*/}" != go_sleeps.txt ] || paths+=("$file")
done < "$scratch/listing"
bash "$reader" "$checkout" "$commit" "$out" "${paths[@]}" "$testsleep/seed.txt" "$testsleep/sleeps.txt" ||
  fail "cannot read the lists of $commit"
