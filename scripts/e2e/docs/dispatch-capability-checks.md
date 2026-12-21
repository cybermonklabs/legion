# dispatch-capability-checks.sh

- `dispatch-capability-checks.sh`

  Dispatch's `POST /api/v2/me/capability-checks` answers every credential class with the verdict of the call it judges, and the base build serves no such route.
  The proof starts both builds and runs only by workflow dispatch on a branch.

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/dispatch-capability-checks.sh
```

`TestCapabilityChecksLive` starts real Dispatch processes on separate databases in the loopback PostgreSQL server with pgvector that `LEGION_TEST_PG_DSN` names.
The head's server lists no project repository reader, so it serves a service-account token on every route.
The test signs a person in through `dev-oidc-issuer` and makes two issues of one project with the same status and priority.
Its `verdicts` subtest takes each credential class of [`dispatch-openapi-document.sh`](./dispatch-openapi-document.md#dispatch-openapi-documentsh): the browser sign-in, the person's broker token, a service's broker token with no person, the box sign-in's token with approve, the results-only token, the approve-only token, the read-only broker token, the token with a cut, the read-only and the writing personal tokens, the shared agent token and the service-account token.
It takes three broker tokens beside them: a person's broker token held to that project, a token the broker minted for a person's pod, and a delegated token, whose subject is the session it proves and whose act is that project's Legion daemon.
For each class it asks about one `dispatch_issue_update` that sets the first issue's title, then sends the same `PATCH` with that credential to the second issue, so the call changes nothing the check reads.
A personal token, the shared agent token and a service-account token name the acting session in the check's `policy` and in the `PATCH` body.
Each check must answer `200` with one step whose verdict and code equal the `PATCH`'s answer, and each step and its `PATCH` answer are logged.
The browser sign-in, the person's broker token, the person's pod's token, the project-scoped token, the writing personal token, the shared agent token and the service-account token must be allowed.
The results-only, approve-only and read-only tokens must be denied with their limited-token codes, the token with a cut must be denied, and a service's broker token with no person must be denied `SIGN_IN_REQUIRED`.
The delegated token must be denied `DELEGATION_ONLY_TOKEN`, since a title change is no text answer, and the box sign-in's token is held to its `PATCH`'s answer alone.
Its `no-credential` subtest sends the check with no credential and wants `401` with no verdict.
Its `read-only-message` subtest sends the read-only broker and personal tokens to `POST /api/v2/issues`, `POST /api/v1/issues` and `GET /ws/live`.
Each answer must be `403 READ_ONLY_TOKEN` with one message, which names the GET routes Dispatch classes as reads and `POST /api/v2/me/capability-checks`.
Its `base` subtest wants `404 NO_ROUTE` for the check from the base build, and a read-only refusal there that names no caller-introspection route.

The run is [`lib/dispatch-live-test.sh`](./lib/dispatch-live-test.md#libdispatch-live-testsh)'s, which [`dispatch-openapi-document.sh`](./dispatch-openapi-document.md#dispatch-openapi-documentsh) shares.
The script builds the checkout's `envoy-dispatch` and `dev-oidc-issuer` unless `DISPATCH_BIN` or `ISSUER_BIN` supplies the corresponding executable.
By default it reads the merge base of `main` and the checkout's commit with git ([`lib/merge-base.sh`](./lib/merge-base.md#libmerge-basesh)), fetches that commit from `origin` only if the checkout lacks it, and builds it in a directory of its own.
Set `BASE_COMMIT` to build a different commit or `BASE_BIN` to supply the base binary without reading, fetching or building it.
It needs Go, Python 3 and libpq; building the base also needs Git and tar.

The hosted proof runs only on request, since a nightly run at `main` has no distinct merge base:

```sh
gh workflow run e2e.yaml --repo cybermonklabs/legion --ref <branch> -f script=dispatch-capability-checks
```

A pass has `--- PASS: TestCapabilityChecksLive` and its four named subtest pass lines in the job log, followed by `dispatch capability checks e2e: PASS in <n>s: TestCapabilityChecksLive passed`.
A failing local run names the failing step and prints the directory that holds its logs.
For the negative control, set `DISPATCH_BIN` to a base executable that predates the route: its `verdicts`, `no-credential` and `read-only-message` subtests fail, since the check answers `404 NO_ROUTE` and the read-only message names no `POST /api/v2/me/capability-checks`.
