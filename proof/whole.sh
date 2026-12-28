#!/usr/bin/env bash
# whole.sh <variant>...: the build half of ci's step after a change of the package api, once per variant, on four
# processors and a hosted runner's budget. A build of the unchanged tree with every processor fills the cache first.
# "old" is the table before this change, "new" the committed one, and "<variant>+first" builds the test archive of
# api before the rest.
set -uo pipefail
cd "$(git rev-parse --show-toplevel)" || exit 1
source proof/lib.sh
all=$(nproc) base=$work/base
mem=$(($(cat /sys/fs/cgroup/memory.max) / 1048576 * 6 / 10))
select_api
watched warm build "${ci[@]}" --disk_cache="$base" --jobs="$all" --local_resources=cpu="$all" --local_resources=memory="$mem" \
  --target_pattern_file="$out/selection.txt" > "$out/warm.txt"
tail -3 "$out/warm.txt"
note "cache $(du -sm "$base" | cut -f1) MB"
tar -C "$base" -cf "$work/cache.tar" . && note "archive $(du -m "$work/cache.tar" | cut -f1) MB" && "$RT_STORE" put "$work/cache.tar" whole.tar
rm -f "$work/cache.tar"
file=$(git ls-files "$api/*.go" | grep -v '_test\.go$' | grep -v "$api/.*/" | head -1)
printf '\n// LargeCompilesProof is a new exported name.\nfunc LargeCompilesProof() int { return 1 }\n' >> "$file"
note "changed $file"
source proof/rounds.sh
