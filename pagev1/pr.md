# refactor(dispatch): the page reads and changes projects, daemons and sign-in approvals at /api/v2 (INFRA-10470)

## Outcome

The web page asks for projects, a project's architecture sources, its Legion daemon, the linked GitHub account and the answering model at `/api/v2`, and it approves a machine login there.
A person sees and may do the same as before.
The old addresses stay served, so a page that is open since before this change keeps working.

## Why

INFRA-10470 moves each caller of these `/api/v1` addresses to `/api/v2`, so that the old addresses can end.
The page was the last caller that a person uses.

## Change

| Call of the page | Old | New |
|---|---|---|
| The project list | `GET /api/v1/projects`, an array | `GET /api/v2/projects`, pages, each read |
| A new project | `POST /api/v1/projects` | `POST /api/v2/projects` |
| A project's architecture sources | `GET /api/v1/projects/{key}/architecture-sources`, an array | the same path at `/api/v2`, pages, each read |
| A project's Legion daemon | `GET`, `PUT`, `DELETE /api/v1/projects/{key}/legion/daemon` | the same path at `/api/v2` |
| The approval of a machine login | `POST /api/v1/credential-requests/{id}/approve` | `PUT /api/v2/credential-requests/{id}/state` with `approved` |
| Whether an answering model is set | `GET /api/v1/going/capability` | `GET /api/v2/settings/text-model` |
| The linked GitHub account | `GET /api/v1/me/github-account` | the same path at `/api/v2` |

- The two lists are read whole with the client's existing reader of pages.
- A project's default repository is `default_repository` in the new answer, and the credential's id of an approval is `decided.credential_id`.
- The browser tests that wait for one of these requests, the fake server and the recordings move with the page.
  The recorded answers are the ones recorded at the old addresses, in the new addresses' form.
- The acceptance scripts, the load test's replay seed, the card-questions script, the approve check's scan and the preview's link seeder use the projects' `/api/v2` addresses.

These stay at the old address:

- `GET /api/v1/credential-requests`, which a change of its own moves.
- The architecture read that the page sends inside `GET /api/v1/reference-reads`, and that carrier, which a change of its own moves.
- Lines of `packages/dispatch/e2e` that take a type from the old document: `createProject` in `api.ts`, `preview/preview-copy.ts` and their tests.
- Tests of the fake server that use the old list as an example, and the tests that compare both versions of the GitHub account.

## Proven by

- At `9ff171c640eb`, on an older `main`, 61 of 71 targets passed: the four type checks, the page's unit tests, the fake server, the recordings, the three other browser engines and every stub shard among them.
- At `677707a2b16d`, this head, 20 of 21 targets passed: the ten that had not passed before, and again the page's unit tests for the client, settings and credentials, the fake server, the recordings and three of the four type checks.
- Each browser test file that this change touches passed in one of the two runs, except the two named under Verification.
- `typecheck_app` is red at this head, with two errors, both in `web/src/features/issue-page/timeline/Timeline.tsx` (lines 1170 and 1185), a file this change does not touch.
  #22343 passes `size="compact"` there, and #22352, which landed two and a half minutes later, took `"compact"` out of the type.
  The base of this branch holds both. #22584 repaired it on `main`, so a join with `main` takes the two errors away.

## Not proven

- No recording was made again from a running server. The recordings were rewritten from their recorded `/api/v1` answers, and `stub_recordings_test` holds each against the `/api/v2` document.
  For the project list, the recordings also hold one answer that the server gave at `/api/v2`. The rewritten answers have its envelope, its fields in the same order and its headers. For the architecture sources and the Legion daemon they hold none.
- `e2e/refetch-budget.e2e.ts:492` failed in the first run and passed in the second, and nothing was repaired for it.
  The test leaves the page's timed reads out of its count by a mark. Since #13773 the client sends each request from a microtask, after the mark is gone, so a timed read of the credential requests can count. This change does not repair that.
- `e2e/refresh-freshness.e2e.ts:268` failed in the first run and passed in the second, and nothing was repaired for it. The edited text did not show within the test's 2 seconds. Why that read was late is not known.
- `e2e/shell.e2e.ts:118` failed in Firefox in the first run and passed in the second. Its cause is not known.
- Who may make each call was read from the recorded callers' answers and the routes' declarations, and not run again.
- The acceptance scripts were not run against a server; their syntax and the changed filters were.

## Contract change census

No route, type or schema changes. The page sends these addresses, which the released server already serves:

- `GET`, `POST /api/v2/projects`
- `GET /api/v2/projects/{key}/architecture-sources`
- `GET`, `PUT`, `DELETE /api/v2/projects/{key}/legion/daemon`
- `PUT /api/v2/credential-requests/{id}/state`
- `GET /api/v2/settings/text-model`
- `GET /api/v2/me/github-account`

Readers of the answers in the page: `web/src/api/client.ts`, `features/issue/RepoControl.tsx`, `features/settings/ProjectsSection.tsx`, `features/settings/useLegionDaemons.ts`, `features/search/SearchPalette.tsx`, `features/credentials/MachineLoginPage.tsx`, `features/refs/project-keys.ts`, `features/sidebar/Sidebar.tsx`, `components/ProjectSelect.tsx`.

## Verification

Two runs on the build cluster:

- `9ff171c640eb`: 61 of 71 targets passed. Of the ten others, one held a fault of this change, in `e2e/architecture.e2e.ts`, which is repaired. In four no test ran, three ran out of time, and two each had one failed test, described under "Not proven".
- `677707a2b16d`: 20 of 21 targets passed, those ten among them. Red: `//packages/dispatch:typecheck_app`, for the reason under "Proven by".

Not run: `//packages/dispatch:e2e_going_agent` and `//packages/dispatch:e2e_verified_github_ui_1` to `_11`, which hold two of the changed tests.
