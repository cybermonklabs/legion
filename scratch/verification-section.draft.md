All runs were on the remote runner. At `4d4def99`, the merge with `main` at `50aa0c3a`, except where a row names another commit.

| What ran | Result |
|---|---|
| The five labels below, with `bazel test` | running |
| `envoy-dispatch settings` of production's build, at the head and at the merge base | the same 1,558 lines |
| `go run -tags testhooks ./cmd/dispatch openapi`, then `git diff` | no change |
| `go vet` with `testhooks`, with no tag, and with `testhooks twobuild` | no finding |
| The types of `packages/dispatch` and `packages/envoy-client`, and `recordings-contract.test.ts` | running |
| Every Go package under `packages/envoy/internal/dispatch`, and `dispatch_test`, `dispatch_multiprocess_test` and `//:gazelle_test` | running |

**The negative controls,** at `2cd19636`. Only tests have changed since, beside the merge of `main`.

- Without the check of the request, the tests' program gives each of the eight callers the old handler, and the page's `fetch` gets `200`. Four tests and the browser test fail.
- Without its file in `routes/v2/ended`, `PUT /api/v2/issues/{key}/decisions/{block_id}/state` answers `404 NO_ROUTE` in both programs, and `TestEachV2RouteOf31DecemberIsServedOrEnded` names the file to add.
