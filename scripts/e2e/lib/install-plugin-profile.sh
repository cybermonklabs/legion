#!/usr/bin/env bash
set -euo pipefail

me=install-plugin-profile
refuse() {
  echo "$me: $*" >&2
  echo "usage: $0 --package <pi-envoy|pi-legion|pi-dispatch> --profile <name> --home <dir> --dest <dir> [--tarball <file>]" >&2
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
tarball=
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
  --tarball)
    [ $# -ge 2 ] && [ -n "$2" ] || refuse "--tarball needs a value: the package's tarball, as lib/pack-plugin.sh packs it"
    tarball=$2
    shift 2
    ;;
  *) refuse "unknown argument: $1" ;;
  esac
done
[ -n "$have_package" ] || refuse "--package is required: pi-envoy, pi-legion or pi-dispatch, the plugin to install"
case "$package" in
pi-envoy | pi-legion | pi-dispatch) ;;
*) refuse "--package '$package' is not a plugin this checkout packs; it is pi-envoy, pi-legion or pi-dispatch" ;;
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
[ -z "$tarball" ] || [ -f "$tarball" ] || refuse "--tarball $tarball is not a file"

trimmed=${profile#"${profile%%[![:space:]]*}"}
trimmed=${trimmed%"${trimmed##*[![:space:]]}"}
if [ -z "$trimmed" ] || [ "$trimmed" = default ]; then
  refuse "--profile '$profile' is OMP's default profile, the one plain \`omp\` uses; name a dedicated profile"
fi

[ -n "${HOME:-}" ] || refuse "HOME is unset or empty, so --home cannot be checked against it"
home=$(realpath -m -- "$home")
[ "$home" != "$(realpath -m -- "$HOME")" ] || refuse "--home $home is your own HOME; give the profile a home of its own (make_omp_home, lib/omp-home.sh)"
[ -d "$home/.omp" ] || refuse "--home $home has no .omp directory; make it with make_omp_home (lib/omp-home.sh)"

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
dest=$(realpath -m -- "$dest")
case "$dest/" in
"$root"/*) refuse "--dest $dest is inside the checkout $root, where jj would snapshot the unpacked plugin" ;;
esac
if [ -e "$dest" ] && { [ ! -d "$dest" ] || [ -n "$(ls -A -- "$dest")" ]; }; then
  refuse "--dest $dest exists and is not an empty directory"
fi

if [ -n "$omp_path" ]; then
  omp=$(realpath -e -- "$omp_path")
  omp_named=$omp
  run_omp() { (cd "$dest" && HOME=$home OMP_PROFILE=$profile "$omp" "$@"); }
else
  pin=${omp_spec:-$(<"$root/.omp-pin")}
  mise where "$pin" >/dev/null 2>&1 || mise install "$pin" >&2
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

[ -n "$tarball" ] || tarball=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" "$package" "$work/pack")
packed=$(tar xzOf "$tarball" package/package.json)
name=$(jq -r .name <<<"$packed")
version=$(jq -r .version <<<"$packed")
case "$package" in
pi-dispatch) package_parent=plugins ;;
*) package_parent=packages ;;
esac
wanted=$(jq -r .name "$root/$package_parent/$package/package.json")
[ "$name" = "$wanted" ] || refuse "--tarball $tarball holds $name, not $wanted, the npm name of $package_parent/$package"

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
