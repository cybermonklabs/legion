**Outcome:** A team ends an old address of Dispatch's API with one line on the route's declaration. Production then answers it with `410`, and the tests that still use it go on.

**Why:** Old addresses could end only together with their code and all their tests, so production kept them until the last test had moved (INFRA-10590). Production now ends them first, and the tests follow.

**Change:**
- `Ended: routing.EndedV1`, `routing.EndedV2` or `routing.EndedBoth` on a route file of `/api/v1`, a row, or an operation of a module. A row that has ended at one version still serves the other, and its address under `/api/internal`.
- Production's program answers an ended address as the address of a deleted route: `410 API_V1_ENDED`, or `410 API_ROUTE_ENDED` with the route to use instead. No index, document or refusal of the API names it. `GET /api/v2/reference-reads` and the command bar still read through the route inside the server.
- The program that the tests start gives the old handler to a request that a test wrote itself, and the `410` to every other request: the page, the `dispatch` command, a plugin, the daemon, the broker, or a program that sends no name. A test's request has the header `X-Dispatch-Test-Call: 1`, or no server took it off a connection (`httptest.NewRequest`).
- Four routes end with it: `GET /api/v1/lenses`, `POST /api/v1/agents/{session_id}/interrupts`, `PUT /api/v2/issues/{key}/decisions/{block_id}/state`, and `PUT /api/v2/issues/{key}/pull-request-attestations/…`, whose address under `/api/internal` stays. Nobody called them for 24 hours, and no program in three repositories calls them ([the proof](https://dispatch.theorem.dev/issues/INFRA-10590/comments/6028efca-fe5f-447b-b04d-59dd068a4806)).
- `routing.OnlyV1` beside `OnlyV2`, for a row that serves `/api/v1` alone.

## How a team ends a route

1. Move the typed calls of the page off the address. For a route of `/api/v2`, move the typed calls of the browser tests too, because its types leave the document. `@legion/contracts` exports the types of the `/api/v1` document, so a test that imports one of an ended route takes it from `@legion/contracts/dispatch-api-v2`.
2. Search the code for the address, and for the parts of it, such as its last words alone: a program can put an address together from parts. Search `packages/daemon` too. Where a test there still calls the address without the mark, write to INFRA-10568: the `ci` of a pull request does not run those tests.
3. Write the line: `Ended: routing.EndedV1`, `routing.EndedV2` or `routing.EndedBoth`.
4. Move the route's file: `packages/envoy/internal/dispatch/api/testdata/v1-routes/` to `v1-ended/`, or `packages/envoy/internal/dispatch/routes/v2/going/` to `ended/`. Its line names the route that took its place, or `none`. A test fails without the file.
5. Write the documents anew: in `packages/envoy`, `go run -tags testhooks ./cmd/dispatch openapi`.

Then take the names of types that no document declares any more out of `rawFieldSchemas`, `schemaNames` and `itemUnions` (`internal/dispatch/api`), and out of `openapi_closed_sets_test.go`: the command of step 5 and that test name them. Where such a type held text with a display tree, move its lines in `packages/dispatch/e2e/stub/recordings-contract.test.ts` to the list of the version that still declares it; that test names them too.

Where the route is open to an approve-only, a results or a deploys token, the refusal of that token no longer names it. Write its recorded bytes anew: `go test -tags testhooks ./internal/dispatch/api/tests/writes -run TestEachAPIRefusalKeepsItsBytes -updateRefusalGoldens`.

A Go test that sends a request over the network makes it with `testcall.NewRequestWithContext` (`packages/envoy/internal/dispatch/testcall`). A browser test that calls the address with its own `fetch` spreads `testCall` (`packages/dispatch/e2e/test-call.ts`) in its headers; `page.request` and `context.request` carry the mark already. Put the mark on no client, transport or `extraHTTPHeaders` that a program or a page shares: it would then pass in the test and get the `410` in production.

**Proven by:** PROVEN

**Not proven:** NOTPROVEN

## Contract change census

| Contract | Written by | Read by | What each reader needs |
|---|---|---|---|
| The field `Ended` (`routing.Policy`, `core.RouteDecl`, `core.RouteRow`) | the declaration of a route | `HasEnded` (`api/core/routes_versions.go`), and through `Announced` each list that the API gives of its routes; `servedMux` (`api/server_going_state.go`), which mounts the routes | nothing: a route without the field is as before |
| The four addresses | Dispatch's server | no program: the search below | nothing. Each `410` names the route that took the place, or says that nothing did |
| The header `X-Dispatch-Test-Call` | `testcall` (Go), `e2e/test-call.ts` (browser tests) | the `testhooks` build alone (`api/api_version_testhooks.go`) | `dispatch-proxy.ts` takes it off what it forwards |
| The documents of `/api/v1` and `/api/v2` under `packages/contracts/schemas` | `envoy-dispatch openapi` | the types of `@legion/contracts`, and the tests that read a document | they lose the four operations and ten types. Two tests of the page take `AgentInterruptResponse` from `@legion/contracts/dispatch-api-v2` |
| `Deps.Unserved` | the router | the `testhooks` build alone | nothing |

The search: `git grep` of each address and of its parts (`lenses`, `interrupts`, `decisions/…/state`, `pull-request-attestations`) over all of cybermonklabs/legion at the head, theorem-labs/agent-infra at `0bdb84a74e59` and sjawhar/dotfiles at `0419928a8a60`. The last two have no caller. In this repository only tests call them, with the mark. The daemon writes another route, `/api/v2/issues/{key}/attestations/…` (`packages/daemon/internal/dispatch/client.go:465`).

Order of the rollout: none. Nothing else has to change before or after this.

## Verification

VERIFICATION

The Bazel labels of the check `c-ended`:

```
//packages/envoy/cmd/dispatch:dispatch_production_build_test
//packages/envoy/internal/dispatch/api/tests/routes:ROUTES_LABEL
//packages/envoy/cmd/dispatch:openapi_check
//packages/envoy/cmd/dispatch:openapi_hooks_check
//packages/dispatch:e2e_full_shard_1028
```

CHECKS_LINE
