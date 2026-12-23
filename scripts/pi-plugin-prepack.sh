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
    skills=(
      agent-secrets asd-ste100 asking-well dispatch-first dispatch-writing-specs
      envoy plain-words spec-statement-review thermonuclear-code-quality
      thermonuclear-deep-review using-dispatch
    )
    ;;
  @sjawhar/pi-legion)
    entry=legion
    mapfile -t skills < <(jq -r '[.[] | objects | .legion] | add | unique | .[]' "$root/packages/pi-shared/src/role-skills.json")
    [ "${#skills[@]}" -gt 0 ] || refuse "no Legion skill is named in $root/packages/pi-shared/src/role-skills.json"
    ;;
  *)
    refuse "unknown plugin package '$1'; the plugins this script packs are @sjawhar/pi-envoy and @sjawhar/pi-legion"
    ;;
  esac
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
if [ "$name" = "@sjawhar/pi-envoy" ]; then
  bun build extensions/envoy.ts --outdir dist --target bun --format esm --external @oh-my-pi/pi-ai --external @oh-my-pi/pi-coding-agent --external @oh-my-pi/pi-tui --external @oh-my-pi/pi-utils --metafile="$metafiles/envoy.json"
  "$root/packages/envoy-client/scripts/build-dispatch-cli.sh" dist "$metafiles/dispatch.json"
  bun "$root/scripts/third-party-notices.ts" "${notice_inputs[@]}" "$metafiles/envoy.json" "$metafiles/dispatch.json" dist/THIRD_PARTY_NOTICES
else
  # Bun re-reads package.json after prepack and packs bundled dependencies by their installed
  # names. Point each local archive spec at the directory we actually ship: a consumer sees
  # a bundled folder, not a missing .tgz to extract or a GitHub package to fetch.
  jq '
    reduce .bundledDependencies[] as $dep (.;
      if (.dependencies[$dep] // "" | startswith("file:") and endswith(".tgz"))
      then .dependencies[$dep] = "file:./node_modules/\($dep)"
      else . end)
  ' package.json > "$metafiles/package.json"
  cat "$metafiles/package.json" > package.json
  bun run build --metafile="$metafiles/extension.json"
  bun "$root/scripts/third-party-notices.ts" "${notice_inputs[@]}" "$metafiles/extension.json" dist/THIRD_PARTY_NOTICES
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
