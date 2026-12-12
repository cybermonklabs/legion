#!/usr/bin/env bash
# Build the smoke recipe in this test, then read the two notices files from that image's bytes.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
image="legion-envoy-smoke-notices:$(basename "$TEST_TMPDIR")-$$"
trap 'docker image rm "$image" >/dev/null 2>&1 || true' EXIT
docker buildx build --load --provenance=false --tag "$image" --file packages/envoy/docker/Dockerfile .
docker run --rm --entrypoint ls "$image" -l \
  /usr/share/doc/legion/THIRD_PARTY_NOTICES /srv/dispatch-web/THIRD_PARTY_NOTICES.txt
docker run --rm --entrypoint grep "$image" -F -A 4 'ce-noslop' \
  /usr/share/doc/legion/THIRD_PARTY_NOTICES
