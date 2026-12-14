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
The expectations are written in `openapi_index_description_test.go`, never read from the generated document.
A route `openAPIIndexScopes` lists must hold exactly its listed scope, the root's table as the route-table test holds it, whatever the base holds, so a base that already carries the mapping compares the same way; a route whose base scopes hold `person` must be listed, and every other route keeps the base's scopes.
A changed description must be the base's changed only by its route's listed substitution: `person scope` named as the route's mapped scope (its `openAPIIndexScopes` or `openAPIHandlerScopes` entry), the rewrites `openAPIDescriptionRewrites` lists whole, or the insertion of ` holding the <scope> scope` after `a personal token` on a route `openAPIFallbackScopes` lists.
Any other edit fails, and so do changed methods, paths, authentication classes and every other field.
`TestTheRouteIndexComparisonAdmitsOnlyTheListedChanges` runs these rules without a server: it admits a base that already carries the mapping, and refuses among other edits an unrelated description edit, a removed scope, a listed route's other scope and an unlisted route whose base holds `person`.
When the base answers `404 NO_ROUTE` for `GET /api/v2/openapi`, the test also checks the base's old `/api/v2` guide name and absence of the service-description links.
When the base already serves the document route, the test logs that fact and does not check those old answers.

The script builds the checkout's `envoy-dispatch` and `dev-oidc-issuer` unless `DISPATCH_BIN` or `ISSUER_BIN` supplies the corresponding executable.
By default it reads GitHub's anonymous compare of `main` with the checkout's commit, fetches the merge base from `origin` only if the checkout lacks it, and builds that commit in a directory of its own.
Set `BASE_COMMIT` to build a different commit or `BASE_BIN` to supply the base binary without comparing, fetching or building it.
A `BASE_COMMIT` that resolves to `HEAD` is refused with a message (`refuse_head_base` in [`lib/merge-base.sh`](lib/merge-base.md)), since the head compared with itself proves nothing.
It needs Go, Python 3 and libpq; building the base also needs Git and tar, and the default comparison uses curl and jq.

The hosted proof runs only on request, since a nightly run at `main` has no distinct merge base:

```sh
gh workflow run e2e.yaml --repo cybermonklabs/legion --ref <branch> -f script=dispatch-openapi-document
```

A pass has `--- PASS: TestOpenAPIDocumentLive` and its three named subtest pass lines in the job log, followed by `dispatch openapi document e2e: PASS in <n>s: TestOpenAPIDocumentLive passed`.
A failing local run names the failing step and prints the directory that holds its logs.
For the negative control, use a base executable that predates the document route and set `DISPATCH_BIN` to that executable too: it lacks the discovery link and answers `404 NO_ROUTE` for `GET /api/v2/openapi`.
