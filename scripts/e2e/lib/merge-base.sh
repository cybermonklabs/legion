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

# fetch_base_commit ROOT SHA leaves the checkout ROOT untouched when it already has the commit
# SHA. Otherwise it fetches SHA from origin: one commit deep into a shallow checkout, and with its
# history into a full one, which stays full. It returns the fetch's status.
fetch_base_commit() {
  local root=$1 sha=$2
  git -C "$root" cat-file -e "$sha^{commit}" 2>/dev/null || {
    if [ "$(git -C "$root" rev-parse --is-shallow-repository)" = true ]; then
      git -C "$root" fetch --depth=1 origin "$sha"
    else
      git -C "$root" fetch origin "$sha"
    fi
  }
}

# refuse_head_base ROOT SHA returns 1, naming both on stderr, when commit SHA is the checkout
# ROOT's HEAD: a proof that compares the head with a base proves nothing against itself.
# Otherwise it returns 0 and prints nothing.
refuse_head_base() {
  local root=$1 sha=$2 head
  head=$(git -C "$root" rev-parse HEAD) || return 1
  if [ "$sha" = "$head" ]; then
    printf 'the base %s is HEAD %s: comparing the head with itself proves nothing; name the commit the change sits on\n' \
      "$sha" "$head" >&2
    return 1
  fi
}
