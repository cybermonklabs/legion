#!/usr/bin/env bash
# fetch-strace.sh <dir>: fetches Debian's strace and each library it needs that the system lacks,
# as the build Job's account (it cannot install packages), unpacks them under <dir>/root, and
# writes <dir>/strace, which runs that strace through the system's dynamic loader with the
# unpacked libraries. The loader's --library-path leaves the environment as it is, so a traced
# program inherits no library path of strace's. apt checks each package against the signed index;
# the script prints each package's sha256.
set -euo pipefail
[[ $# -eq 1 ]] || { printf 'usage: fetch-strace.sh <dir>\n' >&2; exit 2; }
dest=$1
mkdir -p "$dest/debs" "$dest/root"
dest=$(cd -- "$dest" && pwd -P)
apt=()
# The Job's setup leaves apt's index only where it installed packages; without one, an index of
# this script's own, which an account that is not root may fetch.
if ! compgen -G '/var/lib/apt/lists/*_Packages' >/dev/null; then
  mkdir -p "$dest/apt/lists/partial" "$dest/apt/cache/archives/partial"
  apt=(-o "Dir::State::Lists=$dest/apt/lists" -o "Dir::Cache=$dest/apt/cache" -o Debug::NoLocking=1)
  apt-get "${apt[@]}" update -qq
fi
need=()
while read -r package; do
  [[ $(dpkg-query -W -f='${db:Status-Abbrev}' "$package" 2>/dev/null) == "ii "* ]] || need+=("$package")
done < <(apt-cache "${apt[@]}" depends --recurse --no-recommends --no-suggests --no-conflicts --no-breaks \
  --no-replaces --no-enhances strace | grep -E '^[a-z0-9]' | sort -u)
[[ " ${need[*]} " == *" strace "* ]] || need+=(strace)
(cd "$dest/debs" && apt-get "${apt[@]}" download "${need[@]}")
for deb in "$dest"/debs/*.deb; do
  dpkg-deb -x "$deb" "$dest/root"
done
(cd "$dest/debs" && sha256sum -- *.deb)
loader=/lib64/ld-linux-x86-64.so.2
library=$dest/root/usr/lib/x86_64-linux-gnu:$dest/root/lib/x86_64-linux-gnu
printf '#!/bin/sh\nexec %s --library-path %s %s "$@"\n' "$loader" "$library" "$dest/root/usr/bin/strace" >"$dest/strace"
chmod +x "$dest/strace"
"$dest/strace" -V
