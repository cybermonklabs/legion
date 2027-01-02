# The page's calls of the 53 old /api/v1 routes: who may, what differs

Read at main 43294cc05d3f; the lines are those of aeb8e1d9b923. Callers: testdata/caller_answers (read, not run again). Served in production: its own
GET /api/v2/openapi of 2 Jan 04:29Z lists every new address below (asked, not assumed).
"Same" = each recorded caller gets the same status and code at both; the new reads add `Cache-Control: private, no-cache`.

| # | Call, file:line (packages/dispatch/web/src) | Old | New | Who may | What differs, and what the page does with it |
|---|---|---|---|---|---|
| 1 | listProjects, api/client.ts:1712 | GET /api/v1/projects | GET /api/v2/projects | Anyone signed in but a restricted member (403 RESTRICTED_MEMBER at both). The recorded 403 OAUTH_SCOPE_REQUIRED of machines at the new address is the rule of `include=default_assignee`, by the route's declaration; the page's call sends no include. | Array -> page (limit at most 200): read with everyListRow, as the default assignees are. `default_repo` -> `default_repository`, read in RepoControl.tsx:132, :260 and ProjectsSection.tsx:134, :555. `rank_revision` is gone: the page reads it nowhere. |
| 2 | createProject, api/client.ts:1731 | POST /api/v1/projects | POST /api/v2/projects | Same | Same handler body, codes and texts; 201 answer has the members of 1. |
| 3 | listProjectArchitectureSources, api/client.ts:1753 | GET /api/v1/projects/{key}/architecture-sources | same path in /api/v2 | Same | Array -> page; rows are the same type. everyListRow by repo. |
| 4 | getLegionDaemon, api/client.ts:2776 | GET /api/v1/projects/{key}/legion/daemon | same path in /api/v2 | Same | Same handler and answer, null for none. |
| 5 | putLegionDaemon, api/client.ts:2780 | PUT, same path | same path in /api/v2 | Same (26 callers) | Same handler. |
| 6 | deleteLegionDaemon, api/client.ts:2789 | DELETE, same path | same path in /api/v2 | Same (26 callers) | Same handler, 404 NOT_FOUND for none: api/delete-routes.ts:8 moves with it. |
| 7 | approveCredentialRecord, api/client.ts:2878 | POST /api/v1/credential-requests/{id}/approve | PUT /api/v2/credential-requests/{id}/state, `approved` | Same for each of the 13 callers recorded at both | DecisionResponse -> RecordResponse: the credential's id is in `decided.credential_id`, no longer at the top. MachineLoginPage.tsx reads it. An approval without scopes repeated by the same person is 200 as it stands, where the old one relays it again. |
| 8 | getTextModelSetting, api/client.ts:1866 | GET /api/v1/going/capability | GET /api/v2/settings/text-model | Same | `{model_configured, answer: {configured, model}, can_change}` -> `{model_configured}`. The page reads `answer.configured` alone (SearchPalette.tsx:519); the server fills it and `model_configured` from the same condition (going_routes.go:462, access going_routes.go:14), so nothing is lost. |
| 9 | getGitHubAccount, api/client.ts:2764 | GET /api/v1/me/github-account | same path in /api/v2 | Same: a browser sign-in alone | Same handler and answer. |
| - | architectureQuery, features/refs/reference-queries.ts:251 | GET /api/v1/projects/{key}/architecture, sent as `read=` in GET /api/v1/reference-reads (api/client.ts:2628), or alone when that route is absent | NOT MOVED HERE: INFRA-10573 makes this read direct by 4 January 16:00Z | Same, for both routes | /api/v1/reference-reads refuses an /api/v2 read. Once the old architecture route ends, a component's link reads 400 INVALID_QUERY unless INFRA-10573 is on main first. |
| - | getCredentialPending, api/client.ts:2874 | GET /api/v1/credential-requests | GET /api/v2/credential-requests, own commit on scratch/page-credential-requests | Same | INFRA-7486's. `{pending: [...]}` -> page of the same rows. |

## The 53 routes against all running code of the page

Called before this change: the 11 addresses above (GET and POST /projects, GET .../architecture, GET .../architecture-sources, GET, PUT and
DELETE .../legion/daemon, GET /going/capability, GET /me/github-account, GET /credential-requests,
POST /credential-requests/{id}/approve). After it: GET .../architecture (INFRA-10573) and GET /credential-requests (INFRA-7486) alone. No call of the other 42. Searched: web/src, web/public (sw.js calls
/auth/whoami and /api/v2/me/push-subscriptions), web/scripts, index.html, dev-proxy.ts, vite.config.ts, and the
constants of packages/contracts that the page imports; by the address and by each route's tail, without the version.
