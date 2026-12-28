#!/usr/bin/env bash
set -euo pipefail
dir=$1 ref=$2 main=$3 snapshot=$4 source=$5
git init -q "$dir"
cd "$dir"
git remote add origin https://github.com/cybermonklabs/legion
git config remote.origin.promisor true
git config remote.origin.partialclonefilter blob:none
git index-pack --stdin --promisor=snapshot < "$snapshot" >/dev/null
git index-pack --stdin --promisor=source < "$source" >/dev/null
git update-ref refs/remotes/origin/main "$main"
GIT_NO_LAZY_FETCH=1 git checkout -q --detach "$ref"
