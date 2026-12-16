#!/bin/sh
# Install one architecture's authenticated apt download closure from .debs already
# on disk, with no network, no index and no source list, so apt resolves nothing
# the lock does not hold. Usage:
#   apt-install-locked.sh <lock directory> <stem> <debs directory>
# <debs directory> holds the lock's .debs by their filenames (the image build binds
# the debs-<stem> context there, which bazel/oci/inputs.bzl apt_lock_debs fetched by
# each row's sha256). Its .deb set and every file's SHA-256 must equal the lock's
# rows before apt installs one; an extra, missing or changed .deb is refused. There
# is no networked mode: scripts/apt-lock.sh downloads the .debs it verifies itself.
# Keep apt-lock-lib.sh beside this script. APT_LOCK_CAPTURE_DIR, when set by the
# capture generator, retains commands, raw outputs and statuses outside the
# disposable apt work directory. Normal image installs require no capture env.
set -eu
export LC_ALL=C DEBIAN_FRONTEND=noninteractive
script_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
# shellcheck source=scripts/apt-lock-lib.sh
. "$script_dir/apt-lock-lib.sh"
if [ "$#" -ne 3 ]; then
  printf 'apt lock: usage: apt-install-locked.sh <lock directory> <stem> <debs directory>\n' >&2
  exit 2
fi
lock_dir=$1
stem=$2
apt_stem_ok "$stem" || apt_die "invalid lock stem: $stem"
[ -d "$3" ] || apt_die "debs directory is not a directory: $3"
debs=$(CDPATH='' cd -- "$3" && pwd)
architecture=$(apt_run architecture dpkg --print-architecture)
lock=$lock_dir/$stem.$architecture.lock
[ -r "$lock" ] || apt_die "missing lock for running architecture $architecture: $lock"
work=$(mktemp -d "${TMPDIR:-/var/tmp}/apt-locked.XXXXXXXX")
chmod 0755 "$work"

cleanup() {
  status=$?
  trap - 0
  trap '' HUP INT TERM
  set +e
  restore_failed=0
  if [ -f "$work/transients.paths" ]; then
    while IFS= read -r path; do
      if ! rm -rf -- "$path"; then
        printf 'apt lock: failed to remove generated %s\n' "$path" >&2
        status=1
        restore_failed=1
        continue
      fi
      saved=$work/transients$path
      if [ -e "$saved" ] || [ -L "$saved" ]; then
        if ! mv -- "$saved" "$path"; then
          printf 'apt lock: failed to restore %s from %s\n' "$path" "$saved" >&2
          status=1
          restore_failed=1
        fi
      fi
    done < "$work/transients.paths"
  fi
  if [ "$restore_failed" -eq 0 ]; then
    rm -rf -- "$work"
  else
    # Keep failed restoration evidence, rather than deleting the original state.
    printf 'apt lock: failed; remaining work and saved state: %s\n' "$work" >&2
  fi
  exit "$status"
}
trap cleanup 0
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

apt_metadata lock "$lock" > "$work/metadata"
locked_architecture=$(apt_field "$work/metadata" architecture)
[ "$locked_architecture" = "$architecture" ] || apt_die "$lock names architecture $locked_architecture, running architecture is $architecture"
apt_lock_rows "$lock" "$architecture" > "$work/rows"
# A PGDG lock was resolved under the repository key its pgdg_key_sha256 names. The
# caller places that key at /etc/apt/keyrings/pgdg.asc, where the image's own PGDG
# source names it; apt installs local files without it, but a key that is not the
# lock's means the lock and the image disagree on the archive, so it is refused.
if [ -n "$(apt_field "$work/metadata" pgdg_suite)" ]; then
  key_sha256=$(apt_field "$work/metadata" pgdg_key_sha256)
  [ -r /etc/apt/keyrings/pgdg.asc ] || apt_die "$lock is a PGDG lock, and /etc/apt/keyrings/pgdg.asc is missing"
  printf '%s  %s\n' "$key_sha256" /etc/apt/keyrings/pgdg.asc > "$work/key.sha256"
  apt_run pgdg-key-check sha256sum --check --strict "$work/key.sha256"
fi

# The debs directory's .deb set must be the lock's filenames, each a regular file.
awk '{ print $5 }' < "$work/rows" > "$work/expected-files.unsorted"
sort "$work/expected-files.unsorted" > "$work/expected-files"
apt_run deb-inventory find "$debs" -mindepth 1 -maxdepth 1 -name '*.deb' -print > "$work/debs.paths"
: > "$work/present-files.unsorted"
while IFS= read -r deb; do
  [ -f "$deb" ] && [ ! -L "$deb" ] || apt_die "not a regular deb file: $deb"
  printf '%s\n' "${deb#"$debs/"}" >> "$work/present-files.unsorted"
done < "$work/debs.paths"
sort "$work/present-files.unsorted" > "$work/present-files"
if ! cmp -s "$work/expected-files" "$work/present-files"; then
  printf 'apt lock: %s holds a different deb set than %s; expected, then present:\n' "$debs" "$lock" >&2
  cat "$work/expected-files" "$work/present-files" >&2
  apt_die 'extra or missing deb; refusing installation'
fi
: > "$work/debs.sha256"
while read -r name version arch sha256 filename _; do
  printf '%s  %s\n' "$sha256" "$debs/$filename" >> "$work/debs.sha256"
done < "$work/rows"
if [ -s "$work/debs.sha256" ]; then
  apt_run deb-check sha256sum --check --strict "$work/debs.sha256"
fi

# Retain any pre-existing log/aux-cache state, cleaning only what this transaction
# creates. The normal slim bases have none; after transactions work either way.
for path in /var/log/apt /var/log/dpkg.log /var/log/alternatives.log /var/cache/ldconfig/aux-cache; do
  saved=$work/transients$path
  mkdir -p "$(dirname -- "$saved")"
  if [ -e "$path" ] || [ -L "$path" ]; then
    cp -a -- "$path" "$saved"
  fi
  printf '%s\n' "$path" >> "$work/transients.paths"
  rm -rf -- "$path"
done
mkdir -p "$work/lists/partial" "$work/archives/partial"

# Reinstall every lock row from its file even if the same version is installed in
# this base. The source list and parts are /dev/null and the private lists are
# empty, so apt reads no index and can choose nothing but these files and the
# installed state. Packages already supplied by the base/after state and absent
# from the download closure are left alone.
set --
while read -r name version arch sha256 filename _; do
  set -- "$@" "$debs/$filename"
done < "$work/rows"
if [ "$#" -gt 0 ]; then
  # No --no-download: apt reads a local .deb through its own file acquire step, which
  # --no-download skips, and then refuses the file ("Pathname to install is not
  # absolute"). With no source and no list there is nothing else apt could download.
  apt_get install "$work" -o Dir::Etc::sourcelist=/dev/null -o Dir::Etc::sourceparts=/dev/null \
    install --reinstall --no-install-recommends -y "$@"
fi
while read -r name version arch sha256 filename _; do
  target=$name
  [ "$arch" = all ] || target=$name:$arch
  # shellcheck disable=SC2016 # dpkg-query expands these fields, not the shell.
  installed=$(apt_run "after-$name-$arch" dpkg-query -W -f '${db:Status-Status} ${Version} ${Architecture}\n' "$target")
  [ "$installed" = "installed $version $arch" ] || apt_die "$name: expected installed $version $arch, got $installed"
done < "$work/rows"
# A package supplied by the pinned base or an after lock need not have a download
# row, but each original requested package must still be installed.
packages=$(apt_field "$work/metadata" packages)
for name in $packages; do
  # shellcheck disable=SC2016 # dpkg-query expands the field.
  installed=$(apt_run "requested-$name" dpkg-query -W -f '${db:Status-Status}\n' "$name")
  [ "$installed" = installed ] || apt_die "requested package is not installed: $name"
done
# shellcheck disable=SC2016 # Keep the real complete installed-package capture.
apt_run installed-packages dpkg-query -W -f '${Package} ${Version}\n'
printf 'apt lock: installed and verified %s\n' "$lock"
