#!/usr/bin/env bash
# Builds mark-protocol-model-r5b.tar.gz in <out dir>: the model directory as committed (round 5b's model, runs, faults,
# focused starts, evidence, REPORT-r5b.md and r5b-differences.md, with round 5a's files as history), a copy of
# REPORT-r5b.md at the top, and SHA256SUMS of every file. Prints the archive's sha256.
# Usage: mkarchive5b.sh <out dir>   (repository root)
set -u
out=$1
M=tests/models/mark-protocol-r5
stage=$(mktemp -d "$out/r5b-archive.XXXXXX")
mkdir -p "$stage/tests/models"
git archive --format=tar HEAD "$M" | tar -xf - -C "$stage"
cp "$M/REPORT-r5b.md" "$stage/REPORT-r5b.md"
(cd "$stage" && find . -type f ! -name SHA256SUMS -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS)
tar -C "$stage" -czf "$out/mark-protocol-model-r5b.tar.gz" .
rm -rf -- "$stage"
sha256sum "$out/mark-protocol-model-r5b.tar.gz"
