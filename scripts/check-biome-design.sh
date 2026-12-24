#!/usr/bin/env bash
# Check changed Dispatch web and Proof Editor source with the design rules and Biome pinned by Bun.
# //scripts:check_biome_design runs it from its copy of the declared files. DESIGN_LINT_BASE_STATE
# is the runfiles path of the state file of @design_lint_base (bazel/change_base.bzl), which holds
# the design sources at LEGION_BASE_SHA, or the no-base fact CI_COMPARISON_KIND=none.
set -euo pipefail

cd "$(dirname "$0")/.."

if [[ $# != 0 ]]; then
  echo "usage: check-biome-design.sh" >&2
  exit 2
fi
dirs=(packages/dispatch/web/src packages/proof-editor/src)
state=${TEST_SRCDIR:-}/${DESIGN_LINT_BASE_STATE:-}
if [[ -z ${TEST_SRCDIR:-} || -z ${DESIGN_LINT_BASE_STATE:-} || ! -f $state ]]; then
  echo "check-biome-design: no change base state file; run bazel test //scripts:check_biome_design" >&2
  exit 2
fi
base_root=${state%/*}
if [[ $(<"$base_root/paths") != "$(printf '%s/\n' "${dirs[@]}")" ]]; then
  echo "check-biome-design: @design_lint_base reads other paths than ${dirs[*]}; set them in MODULE.bazel's design_lint_base" >&2
  exit 2
fi
case $(<"$state") in
  none)
    echo "check-biome-design: design lint not applicable (base=none, files=0)"
    exit 0
    ;;
  unset)
    echo "check-biome-design: design lint requires LEGION_BASE_SHA" >&2
    exit 2
    ;;
  base) ;;
  *)
    echo "check-biome-design: $state holds '$(<"$state")', and a change base's state is base, none or unset" >&2
    exit 2
    ;;
esac

biome=scripts/node_modules/@biomejs/biome/bin/biome
if [[ ! -x $biome ]]; then
  echo "check-biome-design: $biome is missing; run bun install first" >&2
  exit 2
fi

log=$(mktemp)
head_files=$(mktemp)
base_files=$(mktemp)
trap 'rm -f "$log" "$head_files" "$base_files"' EXIT
# The sha256 and path of each file below the design directories of $1, NUL-terminated and sorted.
design_files() {
  local dir found=()
  for dir in "${dirs[@]}"; do
    if [[ -d $1/$dir ]]; then found+=("$dir"); fi
  done
  if [[ ${#found[@]} != 0 ]]; then
    (cd "$1" && find -L "${found[@]}" -type f -print0 | xargs -0r sha256sum -z --) | LC_ALL=C sort -z
  fi
}
# The changed files: those the head holds with bytes the base does not hold at the same path, as
# git diff --no-renames --diff-filter=AM lists them. The base's bytes are at $base_root/files/<path>.
if ! design_files . >"$head_files" || ! design_files "$base_root/files" >"$base_files" ||
  ! LC_ALL=C comm -z -23 "$head_files" "$base_files" | sed -z 's/^[0-9a-f]\{64\}  //' |
  LC_ALL=C sort -z >"$log"; then
  echo "check-biome-design: could not list changed design files from the change base" >&2
  exit 2
fi
mapfile -d '' -t paths <"$log"
base=sha256:$(sha256sum <"$base_files")
base=${base%% *}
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
