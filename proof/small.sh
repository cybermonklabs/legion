#!/usr/bin/env bash
# small.sh <variant>...: whole.sh's rounds on a machine of a hosted runner's size, from the cache that whole.sh stored.
set -uo pipefail
cd "$(git rev-parse --show-toplevel)" || exit 1
source proof/lib.sh
base=$work/base
mkdir -p "$base"
"$RT_STORE" get whole.tar "$work/cache.tar" || exit 1
tar -C "$base" -xf "$work/cache.tar" || exit 1
rm -f "$work/cache.tar"
select_api
file=$(git ls-files "$api/*.go" | grep -v '_test\.go$' | grep -v "$api/.*/" | head -1)
printf '\n// LargeCompilesProof is a new exported name.\nfunc LargeCompilesProof() int { return 1 }\n' >> "$file"
note "changed $file"
source proof/rounds.sh
