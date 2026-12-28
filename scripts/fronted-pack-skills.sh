#!/usr/bin/env bash
# Shared prepack for front-matter-only skill plugins.
# Reads the npm package name from package.json, derives the plugin-skills name,
# copies each fronted skill into skills/, sets modes, and removes on --restore.
#
# Used by claude-code-cipher, codex-cipher, claude-code-dispatch, codex-dispatch
# and any future plugin whose only skill source is metadata.plugins front matter.
set -euo pipefail

me=$(basename "${BASH_SOURCE[0]}" .sh)

refuse() {
  echo "$me: $*" >&2
  exit 1
}

restore=false
if [ "${1:-}" = --restore ]; then
  restore=true
  shift
fi
[ $# -eq 0 ] || refuse "usage: $me [--restore], from a plugin's root, as its prepack and postpack"

[ -f package.json ] && [ -d skills ] || refuse \
  "no package.json or no skills/ in $PWD; run from a plugin's root, as npm and bun run prepack"

command -v jq > /dev/null 2>&1 || refuse "jq is required"
npm_name=$(jq -r '.name' package.json) || refuse "could not read .name from package.json"
plugin_name=${npm_name#@sjawhar/}
root=$(cd "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")/.." && pwd -P)
repo_skills=$root/skills

listed=$(bun "$root/scripts/plugin-skills.ts" "$plugin_name") ||
  refuse "could not read which skills name $plugin_name in their front matter (scripts/plugin-skills.ts)"
fronted=()
[ -z "$listed" ] || mapfile -t fronted <<< "$listed"
[ "${#fronted[@]}" -gt 0 ] || refuse "no skill's front matter names $plugin_name; this package ships only fronted skills"

if $restore; then
  for name in "${fronted[@]}"; do
    rm -rf "skills/$name"
  done
  # Restore the .gitkeep so the empty skills/ dir survives git
  [ -f skills/.gitkeep ] || touch skills/.gitkeep
  exit 0
fi

# Refuse if a fronted skill is already staged (earlier pack not restored)
for name in "${fronted[@]}"; do
  [ "$name" = ".gitkeep" ] && continue
  if [ -d "skills/$name" ]; then
    if diff -r -q "$repo_skills/$name" "skills/$name" > /dev/null 2>&1; then
      refuse "skills/$name is a staged copy from an earlier pack; run the postpack (--restore) first"
    else
      refuse "skills/$name exists and differs from $repo_skills/$name: resolve it before packing"
    fi
  fi
done

# Copy each fronted skill from the repository's canonical source
for name in "${fronted[@]}"; do
  [ -d "$repo_skills/$name" ] || refuse "skills/$name: no directory $repo_skills/$name"
  [ -f "$repo_skills/$name/SKILL.md" ] || refuse "skills/$name/SKILL.md is missing; every shipped skill must have a SKILL.md"
  cp -R "$repo_skills/$name" "skills/$name"
done
# Remove .gitkeep so it does not appear in the published archive
rm -f skills/.gitkeep

files_list=$(jq -r '.files | if type == "array" then .[] else empty end' package.json) ||
  refuse "$npm_name's package.json could not be read for its files list"
[ -n "$files_list" ] || refuse "$npm_name's package.json has no files list, or an empty one, to set the shipped files' modes from"
shopt -s nullglob nocaseglob
shipped=(package.json README* LICENSE* LICENCE*)
shopt -u nocaseglob
while IFS= read -r entry; do
  case $entry in
    */\*\*) root_entry=${entry%/\*\*} ;;
    *[*?[]*) refuse "files entry \"$entry\" is a pattern whose paths this prepack cannot set the modes of; list a path, or a directory as <dir>/**" ;;
    *) root_entry=$entry ;;
  esac
  if [ -e "$root_entry" ]; then
    shipped+=("$root_entry")
  fi
done <<< "$files_list"

trap 'for name in "${fronted[@]}"; do rm -rf "skills/$name"; done; [ -f skills/.gitkeep ] || touch skills/.gitkeep' EXIT
chmod -R go-w,a+rX -- "${shipped[@]}"
trap - EXIT
