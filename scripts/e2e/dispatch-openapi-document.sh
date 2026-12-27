#!/usr/bin/env bash
set -eu
cd "$(dirname "$0")/../.."
exec bazel test //packages/envoy/cmd/dispatch:dispatch_openapi_document_test
