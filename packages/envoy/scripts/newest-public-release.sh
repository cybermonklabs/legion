#!/usr/bin/env bash
set -euo pipefail

(($# == 0)) || {
  printf 'usage: %s, with candidate tags on standard input, newest first\n' "$0" >&2
  exit 2
}
repository=${GITHUB_REPOSITORY:-cybermonklabs/legion}
error=$(mktemp)
trap 'rm -f -- "$error"' EXIT
while IFS= read -r tag; do
  [[ -n "$tag" ]] || continue
  if visibility=$(gh api "repos/$repository/releases/tags/$tag" --jq \
    'if .draft == false and .prerelease == false then "public"
     elif .draft == true or .prerelease == true then "unpublished"
     else error("invalid release state") end' 2>"$error" </dev/null); then
    case "$visibility" in
    public)
      printf '%s\n' "$tag"
      exit 0
      ;;
    unpublished) ;;
    *)
      printf 'newest-public-release: could not determine whether %s is a public release.\n' "$tag" >&2
      exit 1
      ;;
    esac
  elif ! grep -qF '(HTTP 404)' "$error"; then
    printf 'newest-public-release: could not read the release of %s:\n' "$tag" >&2
    cat -- "$error" >&2
    exit 1
  fi
done
