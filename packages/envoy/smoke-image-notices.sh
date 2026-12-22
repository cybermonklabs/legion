#!/usr/bin/env bash
# packages/envoy/smoke-image-notices.sh: the check //packages/envoy:smoke_image_notices runs, which
# took over the envoy-smoke job's step "List the image's third-party notices". It reads the
# listener image that step read: the one //packages/envoy:smoke_image loaded into this machine's
# Docker under the tag ENVOY_SMOKE_IMAGE names, which the target passes as the argument. The image's
# Dockerfile (packages/envoy/docker/Dockerfile) writes its two notices files, and its build fails
# when a license cannot be determined. This check lists both files in the image, then prints the
# section of /usr/share/doc/legion/THIRD_PARTY_NOTICES that holds ce-noslop's MIT license, which
# ships because envoy-dispatch embeds ce-noslop's plain-words rules
# (packages/envoy/internal/dispatch/writingcheck/plainwords/skill/LICENSE).
#
# Usage: packages/envoy/smoke-image-notices.sh <image>
# Exit: 0 when the image holds both notices files and a line of its Go notices names ce-noslop;
# 1, naming the cause, when the image is not in Docker, a notices file is missing (each missing
# file named), or no line of the notices names ce-noslop; 2 a usage error.
# packages/envoy/smoke-image-notices.test.sh tests it.
set -euo pipefail

name=smoke-image-notices.sh
if [ $# -ne 1 ] || [ -z "$1" ]; then
  echo "usage: $name <image>" >&2
  exit 2
fi
image=$1
go_notices=/usr/share/doc/legion/THIRD_PARTY_NOTICES
web_notices=/srv/dispatch-web/THIRD_PARTY_NOTICES.txt

# A missing image would make each docker run below try to pull it from a registry instead.
docker image inspect "$image" >/dev/null || {
  echo "$name: the image $image is not in this machine's Docker: //packages/envoy:smoke_image builds it, under the tag ENVOY_SMOKE_IMAGE names, before this check runs" >&2
  exit 1
}

missing=()
for file in "$go_notices" "$web_notices"; do
  status=0
  docker run --rm --entrypoint ls "$image" -l "$file" || status=$?
  [ "$status" -eq 0 ] || missing+=("$file (ls -l exited $status)")
done
if [ "${#missing[@]}" -gt 0 ]; then
  for file in "${missing[@]}"; do
    echo "$name: the image $image lacks the notices file $file" >&2
  done
  exit 1
fi

status=0
docker run --rm --entrypoint grep "$image" -F -A 4 'ce-noslop' "$go_notices" || status=$?
if [ "$status" -ne 0 ]; then
  echo "$name: no line of $go_notices in the image $image names ce-noslop (grep -F exited $status): the notices must hold ce-noslop's MIT license, which ships because envoy-dispatch embeds its plain-words rules" >&2
  exit 1
fi
