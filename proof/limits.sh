#!/usr/bin/env bash
# limits.sh <variant>...: the peak and the time of the two largest kinds of compile, alone, under limits of Go's own heap.
set -uo pipefail
cd "$(git rev-parse --show-toplevel)" || exit 1
source proof/lib.sh
"$RT_STORE" get "cache-${CACHE_OF:-$(git rev-parse --short=12 HEAD^)}.tar.zst" "$work/cache.tar.zst" || exit 1
mkdir -p "$work/cache"
zstd -q -d -c "$work/cache.tar.zst" | tar -C "$work/cache" -xf - || exit 1
rm -f "$work/cache.tar.zst"
file=$(git ls-files "$api/*.go" | grep -v '_test\.go$' | grep -v "$api/.*/" | head -1)
printf '\n// limits\n' >> "$file"
cp patches/rules_go-action-memory.patch "$work/main.patch"
for variant in "$@"; do
  cp "$work/main.patch" patches/rules_go-action-memory.patch
  [[ $variant == main ]] || cp "proof/variants/$variant.patch" patches/rules_go-action-memory.patch
  watched "$variant" build "${ci[@]}" --disk_cache="$work/cache" --local_resources=cpu=4 --local_resources=memory=100000 --jobs=1 \
    --norun_validations "//$api:api" "//$api:api_test_inner"
done
python3 proof/show.py "$out"/*/processes.jsonl
