#!/usr/bin/env bash
# people-losscipher-biome.sh FILE...: the repository's Biome over the named files
set -uo pipefail
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"
"$tools/bazel" --output_user_root="$TMPDIR/bazel" build --spawn_strategy=local //bazel/bun:biome >/tmp/b.log 2>&1; echo "BIOME_BUILD_EXIT $?"; tail -5 /tmp/b.log
"$tools/bazel" --output_user_root="$TMPDIR/bazel" cquery --output=files //bazel/bun:biome 2>/dev/null >/tmp/bin; root=$("$tools/bazel" --output_user_root="$TMPDIR/bazel" info execution_root 2>/dev/null)
"$root/$(head -1 /tmp/bin)" check --config-path=biome.json "$@"; echo "BIOME_EXIT $?"
