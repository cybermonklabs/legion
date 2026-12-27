#!/usr/bin/env bash
# usage, from the root of the client's tree: bundle-owner-client.sh ENTRY OUT
set -euo pipefail

entry=$1 out=$2
bun build "scripts/e2e/$entry.ts" --target=bun --format=esm --outdir="$out"
# The client counts its contract from the fixtures of the nearest checkout above its own file.
mkdir -p "$out/packages/contracts/fixtures" "$out/scripts"
cp -R packages/contracts/fixtures/daemon-api "$out/packages/contracts/fixtures/"
cp scripts/daemon-contract.sh "$out/scripts/"
