#!/usr/bin/env bash
set -euo pipefail

fail() {
  printf 'automatic-upgrade-predecessor: %s\n' "$*" >&2
  exit 1
}

[[ $# -eq 2 ]] || fail 'usage: automatic-upgrade-predecessor.sh <full candidate SHA> <empty output dir>'
candidate=$1
[[ $candidate =~ ^[0-9a-f]{40}$ ]] || fail 'the candidate must be a full lowercase commit SHA'
[[ $(git --no-replace-objects rev-parse --verify "$candidate^{commit}") == "$candidate" ]] ||
  fail 'the candidate must name a commit in this checkout'
[[ $(git rev-parse --is-shallow-repository) == false ]] || fail 'the checkout must have full history'
out=$(CDPATH='' cd -- "$2" && pwd -P) || fail 'the output directory must exist'
shopt -s dotglob nullglob
entries=("$out"/*)
[[ -z ${entries[0]:-} ]] || fail 'the output directory must be empty'

case $(uname -s) in
  Linux) os=linux; sha256=(sha256sum) ;;
  Darwin) os=darwin; sha256=(shasum -a 256) ;;
  *) fail 'no Legion release archive for this operating system' ;;
esac
case $(uname -m) in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) fail 'no Legion release archive for this architecture' ;;
esac
bundle=legion-$os-$arch
asset=$bundle.tar.gz
repo=cybermonklabs/legion
image=ghcr.io/${repo}-worker
signer=https://github.com/$repo/.github/workflows/worker-image.yaml@refs/heads/main

work=$(mktemp -d "$out/.predecessor.XXXXXXXX")
archive=$work/$asset
cleanup() {
  rm -f -- "$archive" "$work"/{ancestors,tags,github-error,legion,legiond,predecessor.json}
  rmdir -- "$work"
}
trap cleanup EXIT

github_api() {
  gh api --hostname github.com "$1" 2>"$work/github-error"
}

github_not_found() {
  [[ $(<"$work/github-error") == 'gh: Not Found (HTTP 404)' ]]
}

verify_provenance() {
  local artifact=$1 commit=$2
  shift 2
  gh attestation verify "$artifact" --hostname github.com --repo "$repo" \
    --cert-identity "$signer" --cert-oidc-issuer https://token.actions.githubusercontent.com \
    --source-ref refs/heads/main --source-digest "$commit" --deny-self-hosted-runners \
    --predicate-type https://slsa.dev/provenance/v1 "$@"
}

git --no-replace-objects rev-list "$candidate" >"$work/ancestors" || fail 'could not read the candidate history'
git ls-remote --tags "https://github.com/$repo.git" 'refs/tags/legion-v*' >"$work/tags" ||
  fail 'could not read Legion release tags from GitHub'
eligible=$(awk -v candidate="$candidate" '
  NR == FNR {
    if ($1 != candidate) ancestors[$1] = 1
    next
  }
  {
    tag = $2
    peeled = sub(/\^\{\}$/, "", tag)
    if (!sub(/^refs\/tags\//, "", tag)) next
    if (tag !~ /^legion-v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/) next
    if (peeled || !(tag in commits)) commits[tag] = $1
  }
  END { for (tag in commits) if (commits[tag] in ancestors) print tag, commits[tag] }
' "$work/ancestors" "$work/tags" | LC_ALL=C sort -k1,1Vr) || fail 'could not order the release ancestors'

selected=false
while read -r tag commit; do
  [[ -n $tag ]] || continue
  if ! release=$(github_api "repos/$repo/releases/tags/$tag"); then
    if github_not_found; then
      continue
    fi
    fail "could not read GitHub release $tag"
  fi
  published=$(jq -er --arg tag "$tag" '
    if .tag_name != $tag or (.draft | type) != "boolean" or (.prerelease | type) != "boolean"
    then error("unexpected release metadata")
    else (((.draft or .prerelease) | not) and (.published_at | type == "string" and length > 0))
    | tostring end' <<<"$release") || fail "invalid GitHub release metadata for $tag"
  [[ $published == true ]] || continue

  advertised_digest=$(jq -er --arg asset "$asset" '
    [.assets[] | select(.name == $asset and .state == "uploaded")]
    | if length == 1 then (.[0].digest // "") else error("expected one published archive") end
  ' <<<"$release") || fail "published release $tag has no usable $asset"
  gh release download "$tag" --repo "github.com/$repo" --pattern "$asset" --output "$archive" ||
    fail "could not download $tag/$asset"
  checksum=$("${sha256[@]}" <"$archive")
  archive_sha=${checksum%% *}
  [[ -z $advertised_digest || $advertised_digest == "sha256:$archive_sha" ]] ||
    fail "downloaded $tag/$asset differs from its GitHub release digest"
  if verify_provenance "$archive" "$commit" >/dev/null 2>&1; then
    selected=true
    break
  fi
  if github_api "repos/$repo/attestations/sha256:$archive_sha" >/dev/null || ! github_not_found; then
    fail "provenance for $tag/$asset did not verify against $commit"
  fi
  printf 'Skipping %s because GitHub has no attestation for %s.\n' "$tag" "$asset" >&2
  rm -- "$archive"
done <<<"$eligible"
[[ $selected == true ]] || fail "no published, attested Legion release is a strict ancestor of $candidate"

version=${tag#legion-}
for executable in legion legiond; do
  tar -xOzf "$archive" -- "$bundle/$executable" >"$work/$executable" ||
    fail "$tag/$asset does not contain $bundle/$executable"
  [[ -s $work/$executable ]] || fail "$tag/$asset contains an empty $executable"
  chmod 0755 "$work/$executable"
  reported=$("$work/$executable" version) || fail "$tag/$asset could not report the version of $executable"
  [[ ${reported%%$'\n'*} == "$executable $version commit $commit" ]] ||
    fail "$tag/$asset $executable does not report $version at $commit"
done
checksum=$("${sha256[@]}" <"$work/legion")
binary_sha=${checksum%% *}
checksum=$("${sha256[@]}" <"$work/legiond")
daemon_sha=${checksum%% *}

worker_image=
if worker_digest=$(verify_provenance "oci://$image:${version#v}" "$commit" --format json 2>/dev/null | jq -er --arg image "$image" '
  [.[] | .verificationResult.statement.subject | select(length == 1) | .[0]
   | select(.name == $image) | .digest.sha256 | strings | select(test("\\A[0-9a-f]{64}\\z"))]
  | unique | select(length == 1) | .[0]
'); then
  worker_image=$image@sha256:$worker_digest
else
  printf 'No verified worker image for %s at %s.\n' "$tag" "$commit" >&2
fi

jq -n --arg tag "$tag" --arg commit "$commit" --arg version "$version" \
  --arg binarySha256 "$binary_sha" --arg daemonSha256 "$daemon_sha" --arg workerImage "$worker_image" '
  {tag: $tag, commit: $commit, version: $version, binarySha256: $binarySha256, daemonSha256: $daemonSha256}
  + (if $workerImage == "" then {} else {workerImage: $workerImage} end)
' >"$work/predecessor.json"
mv -- "$work/legion" "$work/legiond" "$work/predecessor.json" "$out"
