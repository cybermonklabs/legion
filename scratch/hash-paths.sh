#!/usr/bin/env bash
# Scratch (INFRA-8856): the sha256 of each path of a list (a directory: of its sorted listing), and
# the text of the name-service files, so two runners' answers can be compared.
set -uo pipefail
while IFS= read -r path; do
  if [ -d "$path" ]; then
    printf '%s  %s/\n' "$(ls -A "$path" | sha256sum | cut -d' ' -f1)" "$path"
  elif [ -e "$path" ]; then
    sha256sum "$path"
  else
    printf 'absent  %s\n' "$path"
  fi
done < "$1"
for f in /etc/hosts /etc/resolv.conf /etc/hostname; do echo "=== $f"; cat "$f" 2>&1; done >&2
# The trees a key of python3's library would hash: each one's file count, size and one digest of all
# its files' digests, to compare between runners.
if command -v python3 >/dev/null; then
  python3 -c 'import sys, sysconfig, site; print(sysconfig.get_path("stdlib")); print("\n".join(site.getsitepackages()))' |
    while IFS= read -r tree; do
      [ -d "$tree" ] || { printf 'absent-tree  %s\n' "$tree"; continue; }
      count=$(find -L "$tree" -type f | wc -l)
      size=$(du -sLk "$tree" | cut -f1)
      digest=$(find -L "$tree" -type f -print0 | sort -z | xargs -0 sha256sum | sha256sum | cut -d' ' -f1)
      printf 'tree %s  %s  files=%s kib=%s\n' "$digest" "$tree" "$count" "$size"
    done
fi
