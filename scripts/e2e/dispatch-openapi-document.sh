#!/usr/bin/env bash
# Run the live document test with the server and PostgreSQL from its Bazel target.
set -eu
cd "$(dirname "$0")/../.."
exec bazel test //packages/envoy/cmd/dispatch:dispatch_openapi_document_test
