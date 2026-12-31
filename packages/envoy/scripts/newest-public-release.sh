#!/usr/bin/env bash
set -euo pipefail

(($# == 0)) || {
  printf 'usage: %s, with candidate tags on standard input, newest first\n' "$0" >&2
  exit 2
}
command -v jq >/dev/null || {
  printf 'newest-public-release: the command jq is necessary. Install it and run this script again.\n' >&2
  exit 1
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
  local index query failed=0 states_read
  query='query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) {'
  for index in "${!tags[@]}"; do
    query+=" r$index: release(tagName: \"${tags[index]}\") { isDraft isPrerelease }"
  done
  query+=' } }'
  answer=$(gh api graphql -f owner="${repository%%/*}" -f name="${repository#*/}" -f query="$query" \
    2>"$error" </dev/null) || failed=1
  if ! states_read=$(jq -er --argjson count "${#tags[@]}" --argjson failed "$failed" '
    [range($count) | "r\(.)"] as $asked
    | (.errors // []) as $errors
    | ($errors | map(.path[1]? // empty | strings)) as $refused
    | if (.data.repository | type) != "object" or ($errors | type) != "array"
        or ($failed == 1) != ($errors != []) or ($refused | length) != ($errors | length)
        or ($refused - $asked) != [] then
        error("not an answer to these lookups")
      else .data.repository as $answers
      | $asked[] as $alias
      | $answers[$alias] as $release
      | if any($refused[]; . == $alias) then "error"
        elif ($answers | has($alias) | not) then "invalid"
        elif $release == null then "none"
        elif ($release | type) != "object" or ($release.isDraft | type) != "boolean"
          or ($release.isPrerelease | type) != "boolean" then "invalid"
        elif $release.isDraft then "draft"
        elif $release.isPrerelease then "unpublished"
        else "public" end
      end' <<<"$answer" 2>/dev/null); then
    printf 'newest-public-release: could not read the release of %s:\n' "${tags[0]}" >&2
    [[ -s $error ]] || printf 'The answer from GitHub does not answer these release lookups.\n' >"$error"
    cat -- "$error" >&2
    exit 1
  fi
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
    error)
      printf 'newest-public-release: could not read the release of %s:\n' "${tags[index]}" >&2
      jq -r --arg alias "r$index" '.errors[] | select(.path[1]? == $alias) | .message' <<<"$answer" >&2
      exit 1
      ;;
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
