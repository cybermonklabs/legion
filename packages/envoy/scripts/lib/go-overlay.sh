# shellcheck shell=bash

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
