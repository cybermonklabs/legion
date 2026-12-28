#!/usr/bin/env bash
set -euo pipefail
cache="${TMPDIR:-/tmp}/gh-$(id -u)/cybermonklabs/legion"
name=job-160618034320.log
copy="$cache/$name"
mkdir -p "$cache"
if [[ ! -f $copy ]]; then
  if mkdir "$copy.claim"; then
    scratch=$(mktemp "$cache/.$name.XXXXXXXX")
    if gh run view -R cybermonklabs/legion --job 160618034320 --log > "$scratch"; then
      test -s "$scratch"
      mv -- "$scratch" "$copy"
    else
      code=$?
      printf 'gh run view exited %s\n' "$code" > "$copy.claim/error.pending"
      mv -- "$copy.claim/error.pending" "$copy.claim/error"
      exit "$code"
    fi
  elif [[ -f $copy.claim/error ]]; then
    cat "$copy.claim/error"
    exit 1
  else
    printf 'UNKNOWN: another reader owns %s and no finished copy is visible\n' "$copy.claim"
    exit 1
  fi
fi
printf '%s\n' "$copy"
wc -l "$copy"
