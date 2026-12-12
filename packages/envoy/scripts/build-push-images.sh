#!/bin/bash
set -euo pipefail

# The shared Dockerfile builds from the repo root: its bun stage bakes the
# dispatch SPA and regenerates the Go contracts from the whole workspace.
cd "$(dirname "$0")/../../.."

# The tag is also the LEGION_COMMIT build argument, which the Dockerfile refuses unless it is a
# full 40-character commit sha.
TAG="${1:?Usage: build-push-images.sh <full 40-character commit sha>}"
REGISTRY="${ENVOY_REGISTRY:?ENVOY_REGISTRY is required (e.g. ghcr.io/your-org/your-repo)}"
DISPATCH_BUILD=$(git rev-parse HEAD)
SOURCE_DATE_EPOCH=$(git log -1 --format=%ct "$DISPATCH_BUILD")

echo "Building and pushing multi-arch image with tag: $TAG"
echo "Registry: $REGISTRY"

echo ""
echo "=== Building envoy:${TAG} ==="
docker buildx build \
  --platform linux/amd64,linux/arm64 \
  --build-arg "LEGION_COMMIT=${TAG}" \
  --build-arg "DISPATCH_BUILD=${DISPATCH_BUILD}" \
  --build-arg "SOURCE_DATE_EPOCH=${SOURCE_DATE_EPOCH}" \
  -t "${REGISTRY}/envoy:${TAG}" \
  -f packages/envoy/docker/Dockerfile \
  --push \
  .
echo "=== Pushed ${REGISTRY}/envoy:${TAG} ==="

echo ""
echo "Image built and pushed with tag: $TAG"
echo "To deploy, set imageTag=$TAG in your stack config and run pulumi up."
