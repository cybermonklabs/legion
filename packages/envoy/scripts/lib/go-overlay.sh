# shellcheck shell=bash
# packages/envoy/scripts/lib/go-overlay.sh
#
# How a check script builds a control from this tree with one patch applied, without writing the
# tree: the files the patch changes are copied, the patch is applied to the copies, and go build's
# -overlay is pointed at them. approve-check.sh and revocation-check.sh build their controls so.
#
# Sourced, never run. A caller uses one function:
#
#   patch_overlay REPO_ROOT PATCH DIR
#       Copies each file PATCH names (its "+++ b/<path>" lines, paths from REPO_ROOT) to
#       DIR/tree/<path>, applies PATCH there (patch -p1), and writes DIR/overlay.json, the
#       {"Replace": {<REPO_ROOT/path>: <DIR/tree/path>}} that go build -overlay reads. It returns
#       the status of the first step that fails, with the patch tool's own words on standard error
#       when the patch does not apply, so it ends a caller under set -e as each step would, and a
#       caller can also test it under ||.

patch_overlay() {
  local root="$1" patch="$2" dir="$3" file replace="{}"
  mkdir -p "$dir/tree" || return
  while IFS= read -r file; do
    mkdir -p "$dir/tree/$(dirname "$file")" || return
    cp "$root/$file" "$dir/tree/$file" || return
    replace="$(jq -c --arg from "$root/$file" --arg to "$dir/tree/$file" '. + {($from): $to}' <<<"$replace")" || return
  done < <(sed -n 's|^+++ b/\([^[:space:]]*\).*|\1|p' "$patch")
  patch -s -p1 -d "$dir/tree" <"$patch" || return
  jq -n --argjson replace "$replace" '{Replace: $replace}' >"$dir/overlay.json"
}
