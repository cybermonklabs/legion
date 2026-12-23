#!/usr/bin/env bash
set -euo pipefail

name=smoke-image-notices.sh
if [ $# -ne 1 ] || [ -z "$1" ]; then
  echo "usage: $name <image>" >&2
  exit 2
fi
image=$1
go_notices=/usr/share/doc/legion/THIRD_PARTY_NOTICES
web_notices=/srv/dispatch-web/THIRD_PARTY_NOTICES.txt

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
