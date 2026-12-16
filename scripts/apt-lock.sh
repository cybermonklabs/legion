#!/bin/sh
# Run INSIDE the request's platform-pinned image, with the checkout read-only:
# apt-lock.sh <request> <arch> <index digest> <platform digest> <out directory>
# The caller resolves the platform manifest on the host, never with a foreign
# APT::Architecture. Output is <stem>.<arch>.lock and <stem>.<arch>.capture/.
# Each lock row records the https URL its .deb is fetched from. A final lock is
# published only after every row was downloaded from that URL with its SHA-256 and
# the offline installer accepted the files, installed them and checked versions.
# The parser and installer stay beside this script; no Python, jq or yq is used.
set -eu
export LC_ALL=C DEBIAN_FRONTEND=noninteractive
script_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
root=$(CDPATH='' cd -- "$script_dir/.." && pwd)
# shellcheck source=scripts/apt-lock-lib.sh
. "$script_dir/apt-lock-lib.sh"
[ "$#" -eq 5 ] || apt_die 'usage: apt-lock.sh <request> <arch> <index digest> <platform digest> <out directory>'
request=$(readlink -f -- "$1")
architecture=$2
case $architecture in amd64|arm64) ;; *) apt_die "unsupported architecture: $architecture" ;; esac
index_digest=$3
platform_digest=$4
out=$5
case $request in "$root/"*.request) ;; *) apt_die "request is not a .request in the checkout: $request" ;; esac
[ -r "$request" ] || apt_die "missing request: $request"
stem=${request##*/}
stem=${stem%.request}
apt_stem_ok "$stem" || apt_die "invalid request stem: $stem"
apt_digest_ok "$index_digest" || apt_die "invalid index digest: $index_digest"
apt_digest_ok "$platform_digest" || apt_die "invalid platform digest: $platform_digest"
mkdir -p "$out"
out=$(CDPATH='' cd -- "$out" && pwd)
final=$out/$stem.$architecture.lock
[ ! -e "$final" ] || apt_die "refusing to replace existing lock: $final"
evidence=$out/$stem.$architecture.capture
mkdir "$evidence" || apt_die "capture directory already exists: $evidence"
work=$(mktemp -d "$evidence/work.XXXXXXXX")
chmod 0755 "$work"
mkdir "$work/tmp"
export TMPDIR="$work/tmp"
export APT_LOCK_CAPTURE_DIR="$evidence"

cleanup() {
  status=$?
  trap - 0
  trap '' HUP INT TERM
  set +e
  if apt_restore_sources "$work"; then
    rm -rf -- "$work"
  else
    printf 'apt lock: source restoration failed; saved state: %s\n' "$work" >&2
    status=1
  fi
  printf '%s\n' "$status" > "$evidence/generator.status"
  exit "$status"
}
trap cleanup 0
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

apt_metadata request "$request" > "$work/request"
apt_run request cp "$request" "$evidence/request"
actual_architecture=$(apt_run architecture dpkg --print-architecture)
[ "$actual_architecture" = "$architecture" ] || apt_die "requested architecture $architecture, running dpkg architecture is $actual_architecture"
architectures=$(apt_field "$work/request" architectures)
case " $architectures " in *" $architecture "*) ;; *) apt_die "$request does not request architecture $architecture" ;; esac
base=$(apt_field "$work/request" base)
[ "${base##*@}" = "$index_digest" ] || apt_die "index digest differs from $request base: $index_digest"
suite=$(apt_field "$work/request" suite)
snapshot=$(apt_field "$work/request" snapshot)
apt_run os-release cat /etc/os-release
# /etc/os-release is a trusted input of the pinned base, not a request program.
# shellcheck disable=SC1091
. /etc/os-release
[ "${ID:-}" = debian ] && [ "${VERSION_CODENAME:-}" = "$suite" ] || apt_die "base reports ${ID:-unknown}/${VERSION_CODENAME:-unknown}; request needs Debian/$suite"

# fetch_lock_debs LOCK DIRECTORY LABEL downloads each row of LOCK into DIRECTORY by
# its filename, from the row's url and held to the row's SHA-256, with apt's own
# downloader. A slim base has no CA certificates, so a snapshot.debian.org row is
# read over http, the scheme apt printed for it; its bytes are still held to the
# row's SHA-256, and the image's repository rule fetches the same path over https.
fetch_lock_debs() (
  lock=$1 directory=$2 label=$3
  mkdir "$directory" || return
  apt_lock_rows "$lock" "$architecture" > "$directory.rows" || return
  while read -r name version arch sha256 filename url; do
    case $url in
      https://snapshot.debian.org/*) fetch=http://snapshot.debian.org/${url#https://snapshot.debian.org/} ;;
      *) fetch=$url ;;
    esac
    apt_run "$label-$name-$arch" /usr/lib/apt/apt-helper download-file "$fetch" "$directory/$filename" "SHA256:$sha256" || return
  done < "$directory.rows"
)

# Earlier transactions execute first against this same base state. Never use a
# checked-in lock of another architecture or silently omit a missing predecessor.
after=$(apt_field "$work/request" after)
for earlier in $after; do
  earlier_lock=$out/$earlier.$architecture.lock
  [ -r "$earlier_lock" ] || apt_die "missing after lock: $earlier_lock"
  apt_metadata lock "$earlier_lock" > "$work/after-metadata"
  [ "$(apt_field "$work/after-metadata" base)" = "$base" ] || apt_die "after lock has another base: $earlier_lock"
  [ "$(apt_field "$work/after-metadata" snapshot)" = "$snapshot" ] || apt_die "after lock has another Debian snapshot: $earlier_lock"
  fetch_lock_debs "$earlier_lock" "$work/after-$earlier" "fetch-after-$earlier"
  APT_LOCK_CAPTURE_DIR=$evidence/after-$earlier \
    apt_run "install-after-$earlier" sh "$script_dir/apt-install-locked.sh" "$out" "$earlier" "$work/after-$earlier"
done

apt_field "$work/request" files > "$work/files"
file_number=0
while read -r source destination; do
  file_number=$((file_number + 1))
  resolved=$(readlink -f -- "$root/$source")
  case $resolved in "$root/"*) ;; *) apt_die "files source leaves checkout: $source" ;; esac
  [ -f "$resolved" ] || apt_die "missing files source: $source"
  apt_run "copy-$file_number" install -D -m 0644 "$resolved" "$destination"
  case $destination in
    /etc/apt/preferences|/etc/apt/preferences.d/*)
      # The source file keeps apt.postgresql.org and its original priorities.
      # Only this disposable resolver copy matches the PGDG archive origin.
      apt_run "archive-preference-$file_number" awk '
        $1 == "Pin:" && $2 == "origin" && $3 == "apt.postgresql.org" && NF == 3 {
          sub(/apt\.postgresql\.org/,"apt-archive.postgresql.org")
        }
        { print }
      ' "$resolved" > "$destination"
      ;;
  esac
done < "$work/files"

pgdg_suite=$(apt_field "$work/request" pgdg_suite)
key_sha256=
key_file=
if [ -n "$pgdg_suite" ]; then
  key_spec=$(apt_field "$work/request" pgdg_key)
  key_url=${key_spec%% *}
  key_dockerfile=${key_spec#* }
  pin_source=$(readlink -f -- "$root/$key_dockerfile")
  case $pin_source in "$root/"*) ;; *) apt_die "PGDG pin source leaves checkout: $key_dockerfile" ;; esac
  key_sha256=$(apt_run pgdg-pin apt_pgdg_pin "$pin_source")
  apt_run pgdg-key-fetch curl -fsSL -o "$evidence/pgdg.asc" "$key_url"
  printf '%s  %s\n' "$key_sha256" "$evidence/pgdg.asc" > "$work/key.sha256"
  apt_run pgdg-key-check sha256sum --check --strict "$work/key.sha256"
  key_file=/etc/apt/keyrings/pgdg.asc
  apt_run pgdg-key-place install -D -m 0644 "$evidence/pgdg.asc" "$key_file"
fi
apt_save_sources "$work"
apt_sources "$suite" "$snapshot" "$pgdg_suite" "$key_file"
apt_run sources cat /etc/apt/sources.list.d/locked.list
mkdir -p "$work/lists/partial" "$work/archives/partial"
apt_get update "$work" update --error-on=any
packages=$(apt_field "$work/request" packages)
# Request parser has already limited these words to Debian package names.
# shellcheck disable=SC2086
apt_get print-uris "$work" install --print-uris --no-install-recommends -y $packages
apt_uri_rows "$evidence/print-uris.stdout" > "$work/uris"
: > "$work/rows.unsorted"
while read -r name version arch filename uri; do
  # No --allow-unauthenticated, trusted=yes, or relaxed checksum operation occurs.
  # apt-cache reads only the signed indexes apt-get update just accepted.
  apt_run "package-$name-$arch" apt-cache \
    -o "Dir::State::lists=$work/lists" \
    -o Dir::Cache::pkgcache= -o Dir::Cache::srcpkgcache= \
    show "$name=$version" > "$work/package-record"
  sha256=$(apt_package_sha256 "$work/package-record" "$name" "$version" "$arch")
  # The row's url is the URI apt printed, with snapshot.debian.org's http written as
  # https; apt_lock_rows refuses any other URL that is not https.
  case $uri in
    http://snapshot.debian.org/*) url=https://snapshot.debian.org/${uri#http://snapshot.debian.org/} ;;
    *) url=$uri ;;
  esac
  printf '%s %s %s %s %s %s\n' "$name" "$version" "$arch" "$sha256" "$filename" "$url" >> "$work/rows.unsorted"
done < "$work/uris"
sort "$work/rows.unsorted" > "$work/rows"
# The candidate is private and removed on failure. The public output directory
# receives no .lock until the real installer has accepted all downloaded bytes.
mkdir "$work/candidate"
candidate=$work/candidate/$stem.$architecture.lock
{
  printf '# apt-lock-v2\n'
  while IFS= read -r line; do printf '# %s\n' "$line"; done < "$work/request"
  printf '# architecture: %s\n# index_digest: %s\n# platform_digest: %s\n' "$actual_architecture" "$index_digest" "$platform_digest"
  if [ -n "$pgdg_suite" ]; then printf '# pgdg_key_sha256: %s\n' "$key_sha256"; fi
  printf '# packages\n'
  cat "$work/rows"
} > "$candidate"
apt_metadata lock "$candidate" > "$work/candidate-metadata"
apt_lock_rows "$candidate" "$architecture" > "$work/validated-rows"
fetch_lock_debs "$candidate" "$work/debs" fetch
APT_LOCK_CAPTURE_DIR=$evidence/install \
  apt_run verify-install sh "$script_dir/apt-install-locked.sh" "$work/candidate" "$stem" "$work/debs"
# Restore before publication too: restoration failure must not publish a lock.
apt_restore_sources "$work"
mv -- "$candidate" "$final"
printf 'apt lock: wrote %s; real commands and outputs: %s\n' "$final" "$evidence"
