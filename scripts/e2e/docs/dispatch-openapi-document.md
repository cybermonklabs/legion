# dispatch-openapi-document.sh

Run `bazel test //packages/envoy/cmd/dispatch:dispatch_openapi_document_test` or `bash scripts/e2e/dispatch-openapi-document.sh` from the repository root.
Bazel supplies the Dispatch binary and PostgreSQL.

The test starts Dispatch with and without test hooks.
It checks the routes and links the server publishes, the compressed and plain documents, cache validators across processes, and discovery on successful and refused requests.
It needs no previous release or live credentials.

To capture just the live v2 response from a particular Dispatch executable, use [`served-openapi.sh`](../../../packages/envoy/scripts/README.md#served-openapish).

The test checks the `/api/v2` guide name and the delivery-accept route’s expiry text in the `/api/v1` index.
It also compares the live `/api/v1` index byte for byte with the same build’s offline index.

To compare with an earlier build, supply its Dispatch executable:

```sh
bazel test //packages/envoy/cmd/dispatch:dispatch_openapi_document_test \
  --test_strategy=local --test_env=BASE_BIN=/absolute/path/to/base/envoy-dispatch
```

Use a base that predates the delivery-accept expiry change.
The `without-hooks/base-index` check replaces only that wording in the base response and compares every other byte with the live index.
