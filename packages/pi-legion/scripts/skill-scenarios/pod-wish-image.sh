#!/usr/bin/env bash
# Prepare the entire image context from an exact, reviewed public Legion commit.
set -euo pipefail
umask 077

refuse() { printf 'pod-wish-image: %s\n' "$1" >&2; exit 2; }
[ "$#" = 2 ] || refuse 'usage: pod-wish-image.sh <public-release-commit> <new-absolute-context-directory>'
revision=$1
[[ $revision =~ ^[0-9a-f]{40}$ ]] || refuse 'provide the full 40-character release commit, not a branch or tag'
[[ $2 = /* ]] || refuse 'the context directory must be absolute'
context=$(realpath -m -- "$2")
parent=$(dirname -- "$context")
[ -d "$parent" ] || refuse 'the parent of the context directory must already exist'

# Do not use an operator's Git config, templates, index, object replacements or environment.
source_git() {
  env -i PATH="$PATH" GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null \
    GIT_NO_REPLACE_OBJECTS=1 GIT_TERMINAL_PROMPT=0 git "$@"
}
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../../.." && pwd -P)
if source_git -C "$parent" rev-parse --git-dir >/dev/null 2>&1; then
  refuse 'the context directory must be outside a Git repository'
fi
recipe=packages/pi-legion/scripts/skill-scenarios/pod-wish.Dockerfile
runner=packages/pi-legion/scripts/skill-scenarios/pod-wish-job.sh
[ "$(source_git -C "$root" cat-file -t "$revision")" = commit ] || refuse 'the commit is not in this Legion repository'
source_git -C "$root" cat-file -e "$revision:$recipe" || refuse 'the release commit does not contain pod-wish.Dockerfile'
source_git -C "$root" cat-file -e "$revision:$runner" || refuse 'the release commit does not contain pod-wish-job.sh'
mkdir -- "$context" || refuse 'the context directory must not exist'

# A depth-one fetch carries the release tree and commit, not the source clone's config,
# worktrees, hooks, branch tips, reflogs, unreachable objects or uncommitted files.
source_git init --quiet --bare --template= --initial-branch=release "$context/source.git"
source_git -C "$context/source.git" -c protocol.file.allow=always fetch --quiet \
  --no-tags --no-write-fetch-head --no-recurse-submodules --depth=1 \
  "$root" "$revision:refs/heads/release"
[ "$(source_git -C "$context/source.git" rev-parse HEAD)" = "$revision" ]
[ "$(source_git -C "$context/source.git" rev-list --count HEAD)" = 1 ]
source_git -C "$context/source.git" cat-file blob "$revision:$recipe" >"$context/pod-wish.Dockerfile"
