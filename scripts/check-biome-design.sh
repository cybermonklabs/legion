#!/usr/bin/env bash
# Check changed Dispatch web and Proof Editor source with the design rules and Biome pinned by Bun.
# Set LEGION_BASE_SHA to the comparison commit, or CI_COMPARISON_KIND=none if the run has no base.
set -euo pipefail

cd "$(dirname "$0")/.."

if [[ $# != 0 ]]; then
  echo "usage: check-biome-design.sh" >&2
  exit 2
fi
if [[ ${CI_COMPARISON_KIND+x} ]]; then
  if [[ $CI_COMPARISON_KIND != none || -n ${LEGION_BASE_SHA:-} ]]; then
    echo "check-biome-design: design lint requires a comparison base or CI_COMPARISON_KIND=none, not both" >&2
    exit 2
  fi
  echo "check-biome-design: design lint not applicable (base=none, files=0)"
  exit 0
fi
if [[ -z ${LEGION_BASE_SHA:-} ]]; then
  echo "check-biome-design: design lint requires LEGION_BASE_SHA" >&2
  exit 2
fi
if ! base=$(GIT_NO_LAZY_FETCH=1 git rev-parse --verify --end-of-options "$LEGION_BASE_SHA^{commit}" 2>/dev/null) ||
  ! GIT_NO_LAZY_FETCH=1 git cat-file -e "$base^{commit}" 2>/dev/null; then
  echo "check-biome-design: design lint base $LEGION_BASE_SHA names no commit this checkout holds" >&2
  exit 2
fi
if ! GIT_NO_LAZY_FETCH=1 git merge-base --is-ancestor "$base" HEAD; then
  echo "check-biome-design: design lint base $base must be an ancestor of HEAD" >&2
  exit 2
fi

biome=scripts/node_modules/@biomejs/biome/bin/biome
if [[ ! -x $biome ]]; then
  echo "check-biome-design: $biome is missing; run bun install first" >&2
  exit 2
fi

log=$(mktemp)
trap 'rm -f "$log"' EXIT
GIT_NO_LAZY_FETCH=1 git diff --name-only -z --no-renames --diff-filter=ACMT "$base" HEAD \
  -- packages/dispatch/web/src packages/proof-editor/src > "$log" || {
  diff_status=$?
  echo "check-biome-design: could not list changed design files from base $base (git diff exited $diff_status)" >&2
  exit 2
}
mapfile -d '' -t paths < "$log"
if [[ ${#paths[@]} -eq 0 ]]; then
  echo "check-biome-design: design lint not applicable (base=$base, files=0)"
  exit 0
fi

status=0
"$biome" lint --config-path=biome.design.jsonc --only=plugin --colors=off \
  --max-diagnostics=none --no-errors-on-unmatched --error-on-warnings \
  -- "${paths[@]}" 2>&1 | tee "$log" || status=$?
checked=$(grep -E '^Checked [0-9]+ files? in ' "$log") || checked=
if [[ $checked =~ ^Checked\ ([0-9]+)\ files?\ in\  ]]; then
  files=${BASH_REMATCH[1]}
  if [[ $files == 0 && $status == 0 ]]; then
    echo "check-biome-design: design lint not applicable (base=$base, files=0)"
  else
    echo "check-biome-design: design lint base=$base, files=$files"
  fi
else
  echo "check-biome-design: design lint base=$base, files=unknown" >&2
  if [[ $status == 0 ]]; then
    exit 2
  fi
fi
exit "$status"
