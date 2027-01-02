All runs were on the remote runner. RUNSTATE

| What ran | Result |
|---|---|
| The five labels below, with `bazel test` | FINALROW |
| `envoy-dispatch settings` of production's build, at the head and at the merge base | SETTINGSROW |
| `go run -tags testhooks ./cmd/dispatch openapi`, then `git diff` | DOCSROW |
| `go vet` with `testhooks`, with no tag, and with `testhooks twobuild` | VETROW |
| The types of `packages/dispatch` and `packages/envoy-client`, and `recordings-contract.test.ts` | TYPESROW |
| Every Go package under `packages/envoy/internal/dispatch`, and `dispatch_test`, `dispatch_multiprocess_test` and `//:gazelle_test` | ALLROW |

**The negative controls,** at `2cd19636`. Only tests have changed since, beside the merge of `main`.

- Without the check of the request, the tests' program gives each of the eight callers the old handler, and the page's `fetch` gets `200`. Four tests and the browser test fail.
- Without its file in `routes/v2/ended`, `PUT /api/v2/issues/{key}/decisions/{block_id}/state` answers `404 NO_ROUTE` in both programs, and `TestEachV2RouteOf31DecemberIsServedOrEnded` names the file to add.
