#!/usr/bin/env bash
set -euo pipefail
umask 022

[ "$#" -eq 6 ] || {
  echo "usage: release-image.sh <extract-envoy-image.sh> <crane> <jq> <image repository> <commit> <out>" >&2
  exit 2
}
extract=$PWD/$1
image=$4
commit=$5
out=$PWD/$6
[[ $commit =~ ^[0-9a-f]{40}$ ]] || {
  echo "dispatch_release_image: give a full commit, 40 lower-case hex characters, not '$commit'" >&2
  exit 2
}
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir -- "$work/bin" "$work/home"
ln -s -- "$PWD/$2" "$work/bin/crane"
ln -s -- "$PWD/$3" "$work/bin/jq"
export PATH="$work/bin:$PATH" HOME="$work/home" DOCKER_CONFIG="$work/home/.docker" TMPDIR="$work"

digest=
for try in 1 2 3; do
  if digest=$(timeout 120 crane digest "$image:$commit"); then
    break
  fi
  echo "dispatch_release_image: try $try of 3 to read the digest of $image:$commit failed" >&2
  if ((try == 3)); then
    echo "dispatch_release_image: $image has no image tagged $commit that this machine can read; a release of $commit publishes one" >&2
    exit 1
  fi
  sleep "$((try * 5))"
done
[[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || {
  echo "dispatch_release_image: $image:$commit has the digest '$digest', not sha256:<64 hex>" >&2
  exit 1
}

extracted=
for try in 1 2 3; do
  if timeout 900 bash "$extract" --platform linux/amd64 --image "$image@$digest" --out "$work/image-$try"; then
    extracted=$work/image-$try
    break
  fi
  echo "dispatch_release_image: try $try of 3 to extract $image@$digest failed" >&2
  ((try < 3)) || exit 1
  sleep "$((try * 5))"
done
labelled=$(< "$extracted/COMMIT")
[[ $labelled == "$commit" ]] || {
  echo "dispatch_release_image: $image:$commit is $image@$digest, whose revision label names $labelled, not $commit" >&2
  exit 1
}
cp -R -- "$extracted/." "$out/"
echo "dispatch_release_image: $commit is $image@$digest" >&2
