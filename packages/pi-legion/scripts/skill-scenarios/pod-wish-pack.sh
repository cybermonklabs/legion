#!/usr/bin/env bash
# Package one staged case for the private replay Job. No credential leaves this process tree.
set -euo pipefail
[ "$#" = 3 ] || { echo 'usage: pod-wish-pack.sh <staged-case.json> <case-configuration-directory> <new-bundle.tar.gz>' >&2; exit 2; }
input=$1 config=$2 out=$3
[ -n "${LEGION_ISSUE:-}" ] && [ -n "${KUBERNETES_SERVICE_HOST:-}" ] || {
  echo 'pack real cases only in their authorized collection issue pod' >&2; exit 1;
}
[ ! -e "$out" ] || { echo 'the replay bundle output already exists' >&2; exit 1; }
umask 077
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
mkdir "$scratch/case" "$scratch/source"
jq -e '.issue.repository == "cybermonklabs/legion"' "$input" >/dev/null
commit=$(jq -er '.commit | select(test("^[a-f0-9]{40}$"))' "$input")
id=$(jq -er '.id | select(test("^pw[a-f0-9]{16}$"))' "$input")
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
bun "$here/pod-wish-cases-run.ts" check "$input" "$id"
bun -e 'const { scanForCredentials } = await import(process.argv[1]); const result = await scanForCredentials(process.argv[2], process.env.SKILL_REBUILD_LEGION || "legion"); if (result.result !== "clean") process.exit(3)' "$here/credential-scans.ts" "$input"
git -C "$scratch/source" init --quiet --template=
GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=credential.helper GIT_CONFIG_VALUE_0= \
  GIT_ALLOW_PROTOCOL=https GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0 \
  git -c core.hooksPath=/dev/null -C "$scratch/source" fetch --quiet --depth=1 --no-tags \
    --no-write-fetch-head --no-recurse-submodules https://github.com/cybermonklabs/legion.git "$commit"
git -C "$scratch/source" rev-list --objects --no-object-names "$commit" |
  git -C "$scratch/source" pack-objects --stdout >"$scratch/source.pack"
cp -- "$config/launch.json" "$config/denied-peers.json" "$scratch/case/"
if [ -d "$config/prior" ]; then cp -a -- "$config/prior" "$scratch/case/"; fi
cp -- "$input" "$scratch/case/case.json"
tar -C "$scratch" -czf "$scratch/bundle.tar.gz" case source.pack
bytes=$(stat -c %s "$scratch/bundle.tar.gz")
(( bytes <= 128 * 1024 * 1024 )) || { echo "the compressed replay case exceeds the Job's 128 MiB input limit ($bytes bytes)" >&2; exit 1; }
(set -o noclobber; cat "$scratch/bundle.tar.gz" >"$out")
printf 'packed %s at %s: %s bytes\n' "$id" "$commit" "$bytes"
