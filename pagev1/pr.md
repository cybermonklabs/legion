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
- RESULT OF THE RUN AT `677707a2b16d` GOES HERE

## Not proven

- No recording was made again from a running server. The recordings were rewritten from their recorded `/api/v1` answers, and `stub_recordings_test` holds each against the `/api/v2` document.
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

RESULT OF THE RUN AT `677707a2b16d` GOES HERE

Not run: `//packages/dispatch:e2e_going_agent` and `//packages/dispatch:e2e_verified_github_ui_1` to `_11`, which hold two of the changed tests.
