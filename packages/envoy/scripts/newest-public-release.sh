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

read_tags() {
  local tag
  tags=()
  while ((${#tags[@]} < 100)) && [[ -z $malformed ]] && ! $ended; do
    IFS= read -r tag || ended=true
    [[ -n $tag ]] || continue
    if [[ $tag =~ $automatic_tag || $tag =~ $provider_tag ]]; then
      tags+=("$tag")
    else
      malformed=$tag
    fi
  done
}

read_releases() {
  local index query aliases='' states_read
  query='query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) {'
  for index in "${!tags[@]}"; do
    query+=" r$index: release(tagName: \"${tags[index]}\") { isDraft isPrerelease }"
    aliases+="${aliases:+, }.r$index"
  done
  query+=' } }'
  states_read=$(gh api graphql -f owner="${repository%%/*}" -f name="${repository#*/}" -f query="$query" --jq \
    '.data.repository | ('"$aliases"') | if . == null then "none" elif .isDraft then "draft" elif .isPrerelease then "unpublished" else "public" end' \
    2>"$error" </dev/null) || {
    printf 'newest-public-release: could not read the release of %s:\n' "${tags[0]}" >&2
    cat -- "$error" >&2
    exit 1
  }
  mapfile -t states <<<"$states_read"
}

read_release() {
  if ! states[$1]=$(gh api "repos/$repository/releases/tags/${tags[$1]}" --jq \
    'if .draft == false and .prerelease == false then "public"
     elif .draft == true or .prerelease == true then "unpublished"
     else error("invalid release state") end' 2>"$error" </dev/null); then
    if [[ $(gh_http_status "$error") != 404 ]]; then
      printf 'newest-public-release: could not read the release of %s:\n' "${tags[$1]}" >&2
      cat -- "$error" >&2
      exit 1
    fi
    states[$1]=none
  fi
}

error=$(mktemp)
trap 'rm -f -- "$error"' EXIT
malformed='' ended=false
while :; do
  read_tags
  ((${#tags[@]} == 0)) || read_releases
  for index in "${!tags[@]}"; do
    [[ ${states[index]} != draft ]] || read_release "$index"
    case ${states[index]} in
    public)
      printf '%s\n' "${tags[index]}"
      exit 0
      ;;
    none | unpublished) ;;
    *)
      printf 'newest-public-release: could not determine whether %s is a public release.\n' "${tags[index]}" >&2
      exit 1
      ;;
    esac
  done
  if [[ -n $malformed ]]; then
    printf 'newest-public-release: malformed release tag: %s\n' "$malformed" >&2
    exit 1
  fi
  if $ended; then
    exit 0
  fi
done
