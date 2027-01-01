#!/usr/bin/env bash
# Experiment only: keeps the vet tags repository records and runs the deletion check.
set +e
mkdir -p "$BEP_DIR/vet"
find "$HOME/.cache/bazel" "$RUNNER_TEMP" -path '*/external/@*legion_vet_tags.marker' 2>/dev/null | while read -r marker; do
  key=$(printf '%s' "$marker" | sha256sum | cut -c1-12)
  name=$(basename "$marker" .marker)
  repo="${marker%/*}/${name#@}"
  cp "$marker" "$BEP_DIR/vet/$key.marker"
  cp "$repo/vet_tags.bzl" "$BEP_DIR/vet/$key.vet_tags.bzl"
  cp "$repo/request.json" "$BEP_DIR/vet/$key.request.json"
  printf '%s %s\n' "$key" "$marker" >> "$BEP_DIR/vet/index.txt"
done
BAZEL="${LEGION_TARGET_BAZEL:-bazel}" timeout 1200 bash bazel/go/deletion-check.sh vet_tags > "$BEP_DIR/vet/deletion-check.log" 2>&1
echo "deletion-check exit $?" | tee -a "$BEP_DIR/vet/deletion-check.log"
