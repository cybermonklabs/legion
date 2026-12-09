#!/usr/bin/env bash
# Installs one of this checkout's two Oh My Pi plugins, @sjawhar/pi-envoy (packages/pi-envoy) or
# @sjawhar/pi-legion (packages/pi-legion), into a named OMP profile, packed exactly as the release
# packs it, so a stage proof runs the branch-built plugins while the user's own profiles stay
# untouched. A Legion pane needs both: the daemon's boot gate refuses pi-legion without pi-envoy, so
# every stage installs each in turn, into a --dest of its own.
#
#   scripts/e2e/lib/install-plugin-profile.sh --package <pi-envoy|pi-legion> --profile <name> --home <dir> --dest <dir> [--omp <mise tool spec> | --omp-path <binary>]
#
# --home is the HOME Oh My Pi runs under for the profile, made by make_omp_home (lib/omp-home.sh): the
# profile is <home>/.omp/profiles/<name>, and the caller's own HOME is refused.
#
# Stdout is one line, the installed manifest's path as `omp plugin list --json` reports the plugin
# (so a caller can write `manifest=$(…)`); every step's own output goes to stderr.
#
# The plugin is packed by lib/pack-plugin.sh, the one pack step every branch-built install shares
# (its header maps each step to the release's), then:
#   1. unpack the tarball into <dir>           worker.Dockerfile's `tar xzf ./*.tgz -C /out/<package>`
#   2. OMP_PROFILE=<name> omp plugin install   worker.Dockerfile's `omp plugin install /opt/legion/<package>`
#   3. verify with OMP_PROFILE=<name> omp plugin list
# Steps 2 and 3 run the Oh My Pi the daemon pins (the omp row of .github/ci-tools.yaml) under HOME=<home>, or the build --omp
# names: a stage proof passes the one build its daemon and panes run, so the profile is never
# opened by another. --omp-path names a binary instead, an absolute path to an
# executable file, which runs directly, with no mise at all, as the daemon runs LEGION_OMP_PATH
# (ResolveInvocation, packages/daemon/internal/omplaunch): a Legion issue pod's own Oh My Pi, where
# mise has no build of the pin and installing one downloads it.
# Each source is cited by what it runs, never by line number: the lines move with every edit
# above them. The tarball is written under this run's temp directory, so an interrupted run strands
# no .tgz in the checkout (the release's `rm -f ./*.tgz` guards the same stale-glob case).
set -euo pipefail

me=install-plugin-profile
refuse() {
  echo "$me: $*" >&2
  echo "usage: $0 --package <pi-envoy|pi-legion> --profile <name> --home <dir> --dest <dir>" >&2
  exit 2
}

package=
profile=
home=
dest=
have_package=
have_profile=
have_home=
have_dest=
omp_spec=
omp_path=
while [ $# -gt 0 ]; do
  case "$1" in
  --package)
    [ $# -ge 2 ] || refuse "--package needs a value: pi-envoy or pi-legion, the plugin to install"
    package=$2 have_package=1
    shift 2
    ;;
  --profile)
    [ $# -ge 2 ] || refuse "--profile needs a value: the OMP profile to install into"
    profile=$2 have_profile=1
    shift 2
    ;;
  --home)
    [ $# -ge 2 ] || refuse "--home needs a value: the HOME Oh My Pi runs under for the profile"
    home=$2 have_home=1
    shift 2
    ;;
  --dest)
    [ $# -ge 2 ] || refuse "--dest needs a value: the directory the plugin is unpacked into"
    dest=$2 have_dest=1
    shift 2
    ;;
  --omp)
    [ $# -ge 2 ] && [ -n "$2" ] || refuse "--omp needs a value: the mise tool spec of the Oh My Pi to run (github:cybermonklabs/oh-my-pi@<version>)"
    omp_spec=$2
    shift 2
    ;;
  --omp-path)
    [ $# -ge 2 ] && [ -n "$2" ] || refuse "--omp-path needs a value: the absolute path of the Oh My Pi binary to run"
    omp_path=$2
    shift 2
    ;;
  *) refuse "unknown argument: $1" ;;
  esac
done
[ -n "$have_package" ] || refuse "--package is required: pi-envoy or pi-legion, the plugin to install"
case "$package" in
pi-envoy | pi-legion) ;;
*) refuse "--package '$package' is not a plugin this checkout packs; it is pi-envoy or pi-legion" ;;
esac
[ -n "$have_profile" ] || refuse "--profile is required: the OMP profile to install into"
[ -n "$have_home" ] || refuse "--home is required: the HOME Oh My Pi runs under for the profile"
[ -n "$have_dest" ] || refuse "--dest is required: the directory the plugin is unpacked into"
if [ -n "$omp_path" ]; then
  [ -z "$omp_spec" ] || refuse "--omp and --omp-path both name the Oh My Pi to run; give one"
  case "$omp_path" in
  /*) ;;
  *) refuse "--omp-path $omp_path is not an absolute path" ;;
  esac
  [ -f "$omp_path" ] && [ -x "$omp_path" ] || refuse "--omp-path $omp_path is not an executable file"
fi

# OMP trims the profile name and reads an empty one or "default" as its default profile
# (normalizeProfileName, @oh-my-pi/pi-utils dirs.ts), the one every plain `omp` uses. Any other
# name goes to OMP as given, and OMP refuses one it cannot use.
trimmed=${profile#"${profile%%[![:space:]]*}"}
trimmed=${trimmed%"${trimmed##*[![:space:]]}"}
if [ -z "$trimmed" ] || [ "$trimmed" = default ]; then
  refuse "--profile '$profile' is OMP's default profile, the one plain \`omp\` uses; name a dedicated profile"
fi

# The profile goes under the run's own home, never the caller's: a proof's profile, and a crashed
# proof's leftovers, then live in its work directory (lib/omp-home.sh, make_omp_home).
# An unset or empty HOME is refused first: realpath of it fails inside the substitution, which
# yields an empty string and would pass the comparison below for any --home.
[ -n "${HOME:-}" ] || refuse "HOME is unset or empty, so --home cannot be checked against it"
home=$(realpath -m -- "$home")
[ "$home" != "$(realpath -m -- "$HOME")" ] || refuse "--home $home is your own HOME; give the profile a home of its own (make_omp_home, lib/omp-home.sh)"
[ -d "$home/.omp" ] || refuse "--home $home has no .omp directory; make it with make_omp_home (lib/omp-home.sh)"

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
dest=$(realpath -m -- "$dest")
case "$dest/" in
"$root"/*) refuse "--dest $dest is inside the checkout $root, where jj would snapshot the unpacked plugin" ;;
esac
# `omp plugin install` links <dir> rather than copying it, so <dir> is the installed plugin for as
# long as the profile uses it. Unpacking over an earlier build would leave its stale files behind.
if [ -e "$dest" ] && { [ ! -d "$dest" ] || [ -n "$(ls -A -- "$dest")" ]; }; then
  refuse "--dest $dest exists and is not an empty directory"
fi

# The Oh My Pi the daemon runs, under the run's home, from the unpacked plugin's directory, where no
# mise config is. With --omp-path it is that binary, run directly by its real path, as the daemon
# runs LEGION_OMP_PATH. Otherwise it is --omp's build, else the omp row's, under the operator's mise
# tool store, run as the daemon runs it (packages/daemon/internal/omplaunch): `mise x <pin> --` for
# the tool's environment, and the install's own bin/omp by its absolute path, never an `omp` looked
# up on PATH, where an operator's wrapper could answer instead (and a wrapper's own setup could
# rewrite the profile).
# omp_named is how a refusal below names the Oh My Pi that ran.
if [ -n "$omp_path" ]; then
  omp=$(realpath -e -- "$omp_path")
  omp_named=$omp
  run_omp() { (cd "$dest" && HOME=$home OMP_PROFILE=$profile "$omp" "$@"); }
else
  if [ -n "$omp_spec" ]; then
    pin=$omp_spec
  else
    # The build the omp row of this checkout's .github/ci-tools.yaml pins, read as the worker
    # image's build reads the row.
    # shellcheck source=.github/scripts/ci-tools.sh
    . "$root/.github/scripts/ci-tools.sh"
    pin=$(ci_tools_github_pin omp) ||
      refuse "cannot read the omp row of $root/.github/ci-tools.yaml, the Oh My Pi build this checkout pins"
  fi
  # The install of the one pin reads no root mise.toml of this checkout: the pin needs none, and
  # mise 2026.8.12, the pods' mise until their image moves, rewrites the root mise.lock on every
  # `mise install <tool>` inside the checkout, to lockfile_version 1 with no platform entries
  # (measured on 2026-12-07).
  mise where "$pin" >/dev/null 2>&1 || MISE_IGNORED_CONFIG_PATHS="$root/mise.toml${MISE_IGNORED_CONFIG_PATHS:+:$MISE_IGNORED_CONFIG_PATHS}" mise install "$pin" >&2
  omp=$(realpath -e -- "$(mise where "$pin")/bin/omp" 2>/dev/null) && [ -x "$omp" ] || {
    echo "$me: mise has no executable bin/omp for $pin" >&2
    exit 1
  }
  omp_named="omp $pin"
  mise_data=${MISE_DATA_DIR:-${XDG_DATA_HOME:-$HOME/.local/share}/mise}
  run_omp() { (cd "$dest" && HOME=$home MISE_DATA_DIR=$mise_data OMP_PROFILE=$profile mise x "$pin" -- "$omp" "$@"); }
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/$me.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

tarball=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" "$package" "$work/pack")
packed=$(tar xzOf "$tarball" package/package.json)
name=$(jq -r .name <<<"$packed")
version=$(jq -r .version <<<"$packed")

mkdir -p "$dest"
tar xzf "$tarball" -C "$dest" --strip-components=1
run_omp plugin install "$dest" >&2

listing=$(run_omp plugin list --json)
plugin=$(jq -c --arg name "$name" '[.npm[]? | select(.name == $name)]' <<<"$listing")
if ! jq -e --arg v "$version" 'length == 1 and .[0].version == $v and .[0].enabled == true' \
  <<<"$plugin" >/dev/null; then
  echo "$me: $omp_named plugin list under HOME=$home OMP_PROFILE=$profile does not show $name@$version enabled: $plugin" >&2
  exit 1
fi
installed=$(jq -r '.[0].path' <<<"$plugin")
resolved=$(realpath -m -- "$installed")
if [ "$resolved" != "$dest" ]; then
  echo "$me: profile $profile resolves $name to $resolved, not the unpacked $dest" >&2
  exit 1
fi
echo "$me: $name@$version enabled in OMP profile $profile under $home ($installed -> $dest)" >&2
printf '%s\n' "$installed/package.json"
