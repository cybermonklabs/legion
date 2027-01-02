#!/usr/bin/env bash
set -euo pipefail

me=pi-plugin-prepack
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)

refuse() {
  echo "$me: $*" >&2
  exit 1
}

plugin() {
  case "$1" in
  @sjawhar/pi-envoy)
    entry=envoy
    skills=()
    ;;
  @sjawhar/pi-dispatch)
    entry=extension
    skills=()
    ;;
  @sjawhar/pi-legion)
    entry=legion
    mapfile -t skills < <(jq -r '[.[] | objects | .legion] | add | unique | .[]' "$root/packages/pi-shared/src/role-skills.json")
    [ "${#skills[@]}" -gt 0 ] || refuse "no Legion skill is named in $root/packages/pi-shared/src/role-skills.json"
    ;;
  @sjawhar/pi-cipher)
    entry=
    skills=()
    ;;
  *)
    refuse "unknown plugin package '$1'; the plugins this script packs are @sjawhar/pi-envoy, @sjawhar/pi-dispatch, @sjawhar/pi-legion and @sjawhar/pi-cipher"
    ;;
  esac
  local listed
  listed=$(bun "$root/scripts/plugin-skills.ts" "${1#@sjawhar/}") ||
    refuse "could not read which skills name ${1#@sjawhar/} in their front matter (scripts/plugin-skills.ts)"
  [ -z "$listed" ] || mapfile -t -O "${#skills[@]}" skills <<<"$listed"
  [ "${#skills[@]}" -eq 0 ] || mapfile -t skills < <(printf '%s\n' "${skills[@]}" | LC_ALL=C sort -u)
  [ "${#skills[@]}" -gt 0 ] || refuse "$1 ends with 0 skills; every plugin must ship at least one skill (check front matter in skills/*/SKILL.md)"
}

stage_skills() {
  local dest=$1 skill
  mkdir -p "$dest"
  if [ -n "$(ls -A "$dest")" ]; then
    refuse "$dest is not empty; the staged skills must be the plugin's partition alone"
  fi
  for skill in "${skills[@]}"; do
    [ -d "$root/skills/$skill" ] || refuse "skills/$skill, which $name ships, is not in $root/skills"
    cp -R "$root/skills/$skill" "$dest/$skill"
  done
}

command -v jq >/dev/null 2>&1 || refuse "jq is required"
if [ "${1:-}" = --stage-skills ]; then
  [ $# -eq 3 ] || refuse "usage: $me --stage-skills <package name> <dest dir>"
  name=$2
  plugin "$name"
  stage_skills "$3"
  exit 0
fi
[ $# -eq 0 ] || refuse "usage: $me (as a plugin's prepack, from its root) | $me --stage-skills <package name> <dest dir>"

[ -f package.json ] || refuse "no package.json in $PWD; run from a plugin's root, as npm and bun run prepack"

name=$(jq -r '.name' package.json)
plugin "$name"
bundled=()
if [ -n "$entry" ]; then
  required="[\"dist/$entry.js\"]"
  if ! jq -e --arg bundle "dist/$entry.js" '.omp.extensions == [$bundle]' package.json >/dev/null; then
    refuse "refusing to pack $name with omp.extensions=$(jq -c '.omp.extensions' package.json); rewrite it to $required first (the release and the worker image do in a tree they discard, the e2e pack step in a staged copy)"
  fi

  metafiles=$(mktemp -d)
  trap 'rm -rf "$metafiles"' EXIT
  bun "$root/scripts/bundled-dependencies.ts" "$PWD" >"$metafiles/bundled" ||
    refuse "could not list the packages $name's tarball bundles (scripts/bundled-dependencies.ts)"
  mapfile -d '' -t bundled <"$metafiles/bundled"
  notice_inputs=()
  for dir in "${bundled[@]}"; do notice_inputs+=(--input "$dir/package.json"); done
  case "$name" in
  @sjawhar/pi-envoy)
    for bundle in extensions/envoy.ts src/ask-form-question.ts; do
      bun build "$bundle" --outdir dist --target bun --format esm --minify-whitespace --splitting --external @oh-my-pi/pi-ai --external @oh-my-pi/pi-coding-agent --external @oh-my-pi/pi-tui --external @oh-my-pi/pi-utils --metafile="$metafiles/$(basename "$bundle" .ts).json"
    done
    "$root/packages/envoy-client/scripts/build-dispatch-cli.sh" dist "$metafiles/dispatch.json"
    bun "$root/scripts/third-party-notices.ts" "${notice_inputs[@]}" "$metafiles/envoy.json" "$metafiles/ask-form-question.json" "$metafiles/dispatch.json" dist/THIRD_PARTY_NOTICES
    ;;
  @sjawhar/pi-dispatch)
    bun build src/extension.ts --outfile dist/extension.js --target bun --format esm --metafile="$metafiles/extension.json"
    "$root/packages/envoy-client/scripts/build-dispatch-cli.sh" dist "$metafiles/dispatch.json"
    bun "$root/scripts/third-party-notices.ts" "${notice_inputs[@]}" "$metafiles/extension.json" "$metafiles/dispatch.json" dist/THIRD_PARTY_NOTICES
    ;;
  *)
    bun run build --metafile="$metafiles/extension.json"
    bun "$root/scripts/third-party-notices.ts" "${notice_inputs[@]}" "$metafiles/extension.json" dist/THIRD_PARTY_NOTICES
    ;;
  esac
fi
rm -rf dist/skills
stage_skills dist/skills

files_list=$(jq -r '.files | if type == "array" then .[] else empty end' package.json) ||
  refuse "$name's package.json could not be read for its files list"
[ -n "$files_list" ] || refuse "$name's package.json has no files list, or an empty one, to normalize the shipped modes of"
mapfile -t listed <<<"$files_list"
shopt -s nullglob nocaseglob
always=(package.json README* LICENSE* LICENCE*)
shopt -u nullglob nocaseglob
for shipped in "${listed[@]}"; do
  [ -e "$shipped" ] || refuse "$name's files entry \"$shipped\" is not a path in $PWD; list only paths that exist, so their packed modes can be set"
done
chmod -R go-w,a+rX -- "${listed[@]}" "${always[@]}"
if [ "${#bundled[@]}" -gt 0 ]; then
  find -H "${bundled[@]}" ! -type l \( -perm /022 -o ! -perm -444 -o \( -type d ! -perm -111 \) -o \( -type f -perm /111 ! -perm -111 \) \) -print0 |
    xargs -0 -r chmod go-w,a+rX --
fi
