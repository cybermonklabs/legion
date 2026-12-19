#!/usr/bin/env bash
# Never merged: starts the image built_image_loader loaded into the test Docker, by the tag derived
# from its loader's label, which the target passes in THROWAWAY_IMAGE.
set -euo pipefail
export DOCKER_CONFIG=$TEST_TMPDIR/docker
mkdir -p "$DOCKER_CONFIG"
echo "built-image: DOCKER_HOST=${DOCKER_HOST:-unset} THROWAWAY_IMAGE=$THROWAWAY_IMAGE"
echo "built-image: $(docker image inspect --format '{{.Id}} {{.Os}}/{{.Architecture}}' "$THROWAWAY_IMAGE")"
out=$(docker run --rm "$THROWAWAY_IMAGE" sh -c 'echo "$LEGION_THROWAWAY"')
echo "built-image: the container printed: $out"
[ "$out" = "built by //scratch/shared:throwaway_image" ]
