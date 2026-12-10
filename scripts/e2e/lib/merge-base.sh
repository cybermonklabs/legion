# shellcheck shell=bash
# Sourced by dispatch-openapi-document.sh and broker-boot-recovery.sh; no settings are read here.

# merge_base_sha STATUS BODY prints the SHA from GitHub's compare response only for an
# HTTP 200 with a 40-digit lowercase hexadecimal merge_base_commit.sha. A refusal prints
# the HTTP status and the first 500 bytes of BODY to stderr, with nothing on stdout.
merge_base_sha() {
  local status=$1 body=$2 sha
  if [ "$status" != 200 ]; then
    printf 'GitHub compare HTTP %s: %s\n' "$status" "$(head -c 500 -- "$body")" >&2
    return 1
  fi
  if ! sha=$(jq -r '.merge_base_commit.sha // empty' <"$body") || ! [[ $sha =~ ^[0-9a-f]{40}$ ]]; then
    printf 'GitHub compare HTTP %s did not give a 40-digit lowercase hexadecimal merge_base_commit.sha: %s\n' \
      "$status" "$(head -c 500 -- "$body")" >&2
    return 1
  fi
  printf '%s\n' "$sha"
}
