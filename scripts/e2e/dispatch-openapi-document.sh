#!/usr/bin/env bash
set -eu
cd "$(dirname "$0")/../.."
exec bazel test //packages/envoy/cmd/dispatchd:dispatch_openapi_document_test
