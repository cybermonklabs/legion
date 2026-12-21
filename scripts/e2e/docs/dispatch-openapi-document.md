# dispatch-openapi-document.sh

- `dispatch-openapi-document.sh`

  Dispatch serves its mounted `/api/v2` contract to every credential class, links it from `/api/v2` answers, and leaves the `/api/v1` route index unchanged from the base build.
  The proof starts both builds and runs only by workflow dispatch on a branch.

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/dispatch-openapi-document.sh
```

`TestOpenAPIDocumentLive` starts real Dispatch processes on separate databases in the loopback PostgreSQL server with pgvector that `LEGION_TEST_PG_DSN` names.
Its `document` subtest checks service-description links on HTTP answers, compares the served OpenAPI document with the server's route index, and checks both content codings and conditional requests.
Its `introspection` subtest identifies each credential on a control route, reads the public document with each credential, and holds the limited-token refusal statuses, codes and results or approve lists to the base, whether or not the base already lists its caller-introspection routes.
Its `index-docs` subtest reads the head's `/api/v2` guide name and compares `/api/v1` bytes with the base.
When the base answers `404 NO_ROUTE` for `GET /api/v2/openapi`, the test also checks the base's old `/api/v2` guide name and absence of the service-description links.
When the base already serves the document route, the test logs that fact and does not check those old answers.

The run is [`lib/dispatch-live-test.sh`](./lib/dispatch-live-test.md#libdispatch-live-testsh)'s, which [`dispatch-capability-checks.sh`](./dispatch-capability-checks.md#dispatch-capability-checkssh) shares.
The script builds the checkout's `envoy-dispatch` and `dev-oidc-issuer` unless `DISPATCH_BIN` or `ISSUER_BIN` supplies the corresponding executable.
By default it reads the merge base of `main` and the checkout's commit with git ([`lib/merge-base.sh`](./lib/merge-base.md#libmerge-basesh)), fetches that commit from `origin` only if the checkout lacks it, and builds it in a directory of its own.
Set `BASE_COMMIT` to build a different commit or `BASE_BIN` to supply the base binary without reading, fetching or building it.
It needs Go, Python 3 and libpq; building the base also needs Git and tar.

The hosted proof runs only on request, since a nightly run at `main` has no distinct merge base:

```sh
gh workflow run e2e.yaml --repo cybermonklabs/legion --ref <branch> -f script=dispatch-openapi-document
```

A pass has `--- PASS: TestOpenAPIDocumentLive` and its three named subtest pass lines in the job log, followed by `dispatch openapi document e2e: PASS in <n>s: TestOpenAPIDocumentLive passed`.
A failing local run names the failing step and prints the directory that holds its logs.
For the negative control, use a base executable that predates the document route and set `DISPATCH_BIN` to that executable too: it lacks the discovery link and answers `404 NO_ROUTE` for `GET /api/v2/openapi`.
