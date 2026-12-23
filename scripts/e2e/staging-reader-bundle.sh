#!/usr/bin/env bash
# Run in a trusted build checkout, not in the read-only staging Job.
set -euo pipefail
umask 077
fail() { printf 'staging-reader-bundle: %s\n' "$*" >&2; exit 1; }
[[ $# == 4 || $# == 5 ]] || fail 'usage: staging-reader-bundle.sh COMMIT BUN_REVISION ENTRYPOINT SHA256 [NEW_OUTPUT]'
commit=$1 revision=$2 entry=$3 expected=$4 output=${5:-}
[[ $commit =~ ^[0-9a-f]{40}$ && $expected =~ ^[0-9a-f]{64}$ ]] || fail 'use a full source commit and bundle SHA-256'
[[ $entry =~ ^[a-zA-Z0-9_][a-zA-Z0-9_/.-]*\.ts$ && $entry != *..* ]] || fail 'use a repository-relative TypeScript entrypoint'
[[ -z $output || ( ! -e $output && ! -L $output ) ]] || fail 'output must be a new file'
[[ $(git rev-parse --show-prefix) == '' ]] || fail 'run at the source checkout root'
[[ $(git rev-parse HEAD) == "$commit" ]] || fail 'source commit mismatch'
[[ -z $(git status --porcelain --untracked-files=all) ]] || fail 'source checkout is not pristine'
if ! git --no-replace-objects ls-tree -rtz --name-only "$commit" |
  git --no-replace-objects check-attr --source="$commit" --stdin -z export-ignore export-subst |
  jq -eRs '
    split("\u0000") as $fields |
    ($fields | length - 1) as $count |
    $count > 0 and $count % 3 == 0 and $fields[-1] == "" and
    all(range(2; $count; 3); $fields[.] != "set")
  ' >/dev/null; then
  fail 'cannot archive the exact tree: export-ignore or export-subst is set, or attributes could not be read'
fi
[[ $(bun --revision) == "$revision" ]] || fail 'Bun revision mismatch'

work=$(mktemp -d) || fail 'could not create private bundle directory'
trap 'rm -rf -- "$work"' EXIT
source_tree=$work/source
mkdir -- "$source_tree"
git --no-replace-objects archive --format=tar "$commit" |
  tar -xf - -C "$source_tree" || fail 'could not extract the reviewed source commit'
[[ -f $source_tree/$entry && ! -L $source_tree/$entry && -f $source_tree/bun.lock && ! -L $source_tree/bun.lock ]] ||
  fail 'entrypoint and frozen lockfile must be committed regular files'
if ! (cd -- "$source_tree" && bun install --frozen-lockfile --ignore-scripts) >"$work/install.log" 2>&1; then
  cat "$work/install.log" >&2
  fail 'frozen dependency install failed'
fi
if ! (cd -- "$source_tree" &&
  bun build --target=bun --format=esm --packages=bundle --reject-unresolved --minify --sourcemap=none --env=disable \
    --outfile="$work/reader.mjs" --metafile="$work/metafile.json" "$entry") >"$work/build.log" 2>&1; then
  cat "$work/build.log" >&2
  fail 'reader bundle failed to rebuild'
fi
# Bun reports built-ins without the node: prefix in input imports, even when output imports is empty.
jq -e --arg entry "$entry" '
  (.outputs | length == 1 and all(.[]; .entryPoint == $entry)) and
  (.inputs | length > 0 and has($entry)) and
  all((.inputs, .outputs)[].imports[]?;
    if .external then .path | test("^(node:)?(fs(/promises)?|path)$") else true end)
' "$work/metafile.json" >/dev/null || fail 'bundle has dependencies outside the allowed file and path built-ins'
actual=$(sha256sum <"$work/reader.mjs")
actual=${actual%% *}
[[ $actual == "$expected" ]] || fail "bundle digest mismatch: expected $expected, rebuilt $actual"
if [[ -n $output ]]; then
  (set -o noclobber; cat "$work/reader.mjs" >"$output") || fail 'could not copy verified bundle to new output'
fi
printf '%s\n' "$actual"
