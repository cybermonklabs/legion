# dispatch-openapi-document.sh

- `dispatch-openapi-document.sh`

  Dispatch serves its mounted `/api/v2` contract to every credential class, links it from `/api/v2` answers, and preserves the base build's `/api/v1` route index except for the approved scope and permission-description changes.
  The proof starts both builds and runs only by workflow dispatch on a branch.

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/dispatch-openapi-document.sh
```

`TestOpenAPIDocumentLive` starts real Dispatch processes on separate databases in the loopback PostgreSQL server with pgvector that `LEGION_TEST_PG_DSN` names.
Its `document` subtest checks service-description links on HTTP answers, compares the served OpenAPI document with the server's route index, and checks both content codings and conditional requests.
Its `introspection` subtest identifies each credential on a control route, reads the public document with each credential, and holds the limited-token refusal statuses, codes and results or approve lists to the base, whether or not the base already lists its caller-introspection routes.
Its `index-docs` subtest reads the head's `/api/v2` guide name and compares the complete `/api/v1` JSON with the base.
Changed scopes must replace a base set holding `person` with the route's scopes in the checkout's committed `packages/contracts/schemas/dispatch-openapi.json`, without `person` and keeping every other base scope.
Changed descriptions must match that committed operation and belong to a route whose base scopes held `person` or whose base description named `person` as a scope or as creation authority.
The one other admitted change is on a route whose base declares no scope and that `openapi_index_description_test.go` lists with the scope its personal-token fallback reads: its description may insert ` holding the <scope> scope` after `a personal token`, naming that listed scope and changing nothing else.
Methods, paths, authentication classes and every other field must stay equal.
When the base answers `404 NO_ROUTE` for `GET /api/v2/openapi`, the test also checks the base's old `/api/v2` guide name and absence of the service-description links.
When the base already serves the document route, the test logs that fact and does not check those old answers.

The script builds the checkout's `envoy-dispatch` and `dev-oidc-issuer` unless `DISPATCH_BIN` or `ISSUER_BIN` supplies the corresponding executable.
By default it reads GitHub's anonymous compare of `main` with the checkout's commit, fetches the merge base from `origin` only if the checkout lacks it, and builds that commit in a directory of its own.
Set `BASE_COMMIT` to build a different commit or `BASE_BIN` to supply the base binary without comparing, fetching or building it.
It needs Go, Python 3 and libpq; building the base also needs Git and tar, and the default comparison uses curl and jq.

The hosted proof runs only on request, since a nightly run at `main` has no distinct merge base:

```sh
gh workflow run e2e.yaml --repo cybermonklabs/legion --ref <branch> -f script=dispatch-openapi-document
```

A pass has `--- PASS: TestOpenAPIDocumentLive` and its three named subtest pass lines in the job log, followed by `dispatch openapi document e2e: PASS in <n>s: TestOpenAPIDocumentLive passed`.
A failing local run names the failing step and prints the directory that holds its logs.
For the negative control, use a base executable that predates the document route and set `DISPATCH_BIN` to that executable too: it lacks the discovery link and answers `404 NO_ROUTE` for `GET /api/v2/openapi`.
