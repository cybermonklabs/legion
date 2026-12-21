#!/usr/bin/env bash
# The `prepack` of both Oh My Pi plugins (packages/pi-envoy, packages/pi-legion), which says which
# of the repository's skills/ each ships: a pi-envoy skill joins the list in `plugin` below, and a
# Legion skill joins a row of packages/pi-shared/src/role-skills.json, which `plugin` reads for
# pi-legion. npm and bun run `prepack` with the package
# root as the working directory, so the manifest is $PWD/package.json: the script reads the plugin's
# name and its one extension entry from there, builds that entry into dist/, writes the notices of
# every package the bundle inlines, stages its skills into dist/skills (pi-envoy's `omp.skills`,
# pi-legion's `legion.skills`; `postpack` removes them), and takes group and other write from every
# shipped path, whatever the umask.
#
#   scripts/pi-plugin-prepack.sh                                    as a plugin's prepack
#   scripts/pi-plugin-prepack.sh --stage-skills <package name> <dest dir>
#
# The contract with whoever packs: the release workflow and the worker image, in a tree they then
# discard, and the e2e pack step, in a staged copy of the package, rewrite `omp.extensions` to the
# packed bundle, ["dist/<entry>.js"], before packing. Packing with the source manifest,
# ["extensions/<entry>.ts"], would publish a package whose extension file is absent from the
# tarball (`files` ships dist/ only), so the script refuses any other list, naming the one it found
# and the one it requires.
# In that staged manifest, pi-legion's bundled dependency specs are also pointed at their
# directories in the tarball. The checkout still installs from its locked local archives.
#
# The partition is keyed by package name here, rather than in a manifest field the daemon's
# boot gate would then have to know: the Envoy plugin ships what every session uses, the reviewer's
# pair among them since both harnesses install it, the Legion plugin what a Legion pane's
# prompts load. The two lists must partition skills/ exactly, which
# packages/pi-shared/test/skills-partition.test.ts holds them to; `--stage-skills` stages one list
# alone into a directory of the caller's and builds nothing, for that test and the guards.
set -euo pipefail

me=pi-plugin-prepack
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)

refuse() {
  echo "$me: $*" >&2
  exit 1
}

# Sets `entry` and `skills` for the named plugin; any other name is refused.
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

# The Envoy plugin ships the Dispatch CLI as a second bundle, built by envoy-client's
# scripts/build-dispatch-cli.sh. Its manifest build chains the two, and a forwarded --metafile
# argument would describe only the last bundle, so each gets its own here.
metafiles=$(mktemp -d)
trap 'rm -rf "$metafiles"' EXIT
# The packages this tarball carries whole (`bundledDependencies`, and every package they depend
# on): no bundle inlines them, so each one's licence is named to the notices by its manifest, and
# their modes are set below. A list that cannot be made refuses the pack.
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

# The tarball keeps each file's mode as it is on disk, and that mode is the packer's umask's: a
# checkout and a build under umask 0002, which a systemd user unit runs with, give 0775 and 0664
# where umask 022 gives 0755 and 0644. So every path the pack ships loses group and other write
# here: each entry of the manifest's `files`, and the files `bun pm pack` ships whatever `files`
# says (bun 1.4.4's pack_command.rs: the manifest and the package root's README*, LICENSE* and
# LICENCE* files). Every user gets read, search on each directory, and execute on each file that
# is already executable (chmod's X). The published modes are then the same whoever packs. `files`
# must list paths that exist: a glob or a missing entry would ship, or not, with the packer's
# modes and no word, so each is refused by name.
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
# The packages this tarball carries whole (`bundled`, above) ship with the modes they have in the
# install store, which `files` does not name and the loop above therefore does not reach. Each
# loses group and other write here too, so the published modes of a community skill's files and its
# scripts are the same whoever packs. Only the paths whose mode that changes are touched: under
# Bazel the store is the read-only install of an external repository, whose modes are already
# these, and chmod fails on a read-only file system even where it would change nothing. Links are
# left alone, since a chmod of one changes what it points at.
if [ "${#bundled[@]}" -gt 0 ]; then
  find -H "${bundled[@]}" ! -type l \( -perm /022 -o ! -perm -444 -o \( -type d ! -perm -111 \) -o \( -type f -perm /111 ! -perm -111 \) \) -print0 |
    xargs -0 -r chmod go-w,a+rX --
fi
