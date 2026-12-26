#!/usr/bin/env bash

frozen_copy_bucket_require() {
  [ -n "${COPY_BUCKET:-}" ] || { echo 'COPY_BUCKET must name the private object bucket' >&2; return 1; }
}

frozen_copy_bucket_identity() {
  printf '%s' "$COPY_BUCKET" | sha256sum | cut -c1-64
}
