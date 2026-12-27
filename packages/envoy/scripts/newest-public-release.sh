#!/usr/bin/env bash
set -euo pipefail

(($# == 0)) || {
  printf 'usage: %s, with candidate tags on standard input, newest first\n' "$0" >&2
  exit 2
}
repository=${GITHUB_REPOSITORY:-cybermonklabs/legion}
number='(0|[1-9][0-9]*)'
semver="$number\\.$number\\.$number"
automatic_tag="^(legion|legion-envoy|pi-envoy|pi-legion|claude-envoy|envoy-infra)-v$semver$"
provider_tag="^envoy-infra-aws-v$semver-infra8591\\.[1-9][0-9]*$"

gh_http_status() {
  local err pattern='^gh: .* \(HTTP ([0-9]{3})\)$'
  err=$(<"$1")
  if [[ $err != *$'\n'* && $err =~ $pattern ]]; then
    printf '%s\n' "${BASH_REMATCH[1]}"
  fi
}

error=$(mktemp)
trap 'rm -f -- "$error"' EXIT
while IFS= read -r tag || [[ -n "$tag" ]]; do
  [[ -n "$tag" ]] || continue
  if ! [[ $tag =~ $automatic_tag || $tag =~ $provider_tag ]]; then
    printf 'newest-public-release: malformed release tag: %s\n' "$tag" >&2
    exit 1
  fi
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
  elif [[ $(gh_http_status "$error") != 404 ]]; then
    printf 'newest-public-release: could not read the release of %s:\n' "$tag" >&2
    cat -- "$error" >&2
    exit 1
  fi
done
