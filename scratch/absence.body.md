**Outcome:** An agent on Envoy's native path keeps its issue while the service that reports it as running is away. Dispatch says "unknown" of such an agent, and no longer gives its issue to another one.

**Chain:** #21129, which this stands on, is merged, so the base is `main`. Two pull requests follow: the pages that show the new word, and the list of followers with native ones.

**Why:** Envoy's read service writes the presence of native sessions. While it is away, each presence grows old, and after 20 minutes Dispatch would take every such agent for stopped and free its claim, although it works. No listener knows better (INFRA-9354, `pa-native-absence`).

**Change:** the new rule is off by default and waits for the setting `DISPATCH_NATIVE_FOLLOWERS=on` (`nativeFollowers` in `gcp:Dispatch`).
- **No claim gets free by an old or missing presence** while the read service is away, and for 5 minutes after it is back. Another agent that claims the issue gets a 503 and can try again. A person can still take it.
- **A refused claim does not tell whether a hidden agent runs.** In that time an agent that may not see the holder gets the 409 that a running holder gives.
- **The state reads `unknown`** for each holder that is not live, on the issue, in the lists and for its route, with the reason `absence_unknown`. The filter for issues that an agent can take leaves such an issue out.
- **`GET /api/v2/agents` and `GET /api/v2/agents/states` say `absence_unknown: true`** beside their items in that time. A session that is named but not in the list then reads `unknown`, and not `gone`.
- **The `dispatch` command says it too.** `priorities`, `issues` and `read` call no claim takeable in that time. They print that Envoy can't tell right now whether the holder runs, that the claim may not be free, and to try again in a few minutes.
- **No list fails for it.** A list reads the service's record once and waits at most one second for it. A record that cannot be read counts as "not known", and one warning says when that begins.
- **`on` needs `DISPATCH_SESSION_DELIVERY=envoy`.** Without it the server, `config check`, `migrate` and the component refuse it and name both settings.
- **Also while the setting is off:** while Dispatch cannot read an agent's registration, the agent's page no longer says `Not answering`. It says `Connecting to the session`, and Dispatch asks again.

**Since the first review:**
- **Hidden holder:** the 409 above is new. Before, the 503 told the caller that the hidden agent was not live.
- **Slow record:** a list asked for the record again for each session, without a limit, so one slow read could fail the whole list.
- **One rule:** "not live, and nobody can tell" was written out in six places. It is now one method of `RouteRoster`, and the SQL of the issue lists follows it.
- **Last round:** `ARCHITECTURE.md` names no function that is gone and says who gets the 409, and one list of test dependencies is in Gazelle's order.

**Proven by:**
- **At this head, which has `main` of 2 January, 09:13 UTC, merged in:**
  - `go vet` of each Go package that this changes, in five tag sets (`20270102T092430Z-f72898217c2a-d7a2`).
  - The shards of the API tests, among them claims, issue lists, agents, routes and what a limited reader is told: 38 of 38 (`20270102T092618Z-f72898217c2a-2519`, `20270102T093206Z-f72898217c2a-00de` and `20270102T093543Z-f72898217c2a-9158`).
  - The parts of the API tests that are targets of their own: 40 of 40 (`20270102T095027Z-f72898217c2a-72fa` and `20270102T095819Z-f72898217c2a-a503`).
  - The server process, all 24 shards: 24 of 24 (`20270102T102036Z-f72898217c2a-a221` and `20270102T102259Z-f72898217c2a-b002`).
  - The targets without a database, with the Gazelle and changelog checks: 47 of 47 (`20270102T100136Z-f72898217c2a-9add`).
  - The contracts, the `dispatch` command, the API documents and the docs site: 12 of 12 (`20270102T100501Z-f72898217c2a-07e9`).
  - The older message routes, first part: 20 of 20 (`20270102T102428Z-f72898217c2a-a319`).
  - Still running: the second part of the older message routes, and the walks over all routes. Their numbers come here when they end.
- **At `2dcc2138b548`, before the last join with `main`.** No line of this change differs between that commit and this head.
  - The targets without a database, with the Gazelle and changelog checks: 34 of 34 (`20270102T082528Z-2dcc2138b548-4be0`).
  - The server process, shards 1 to 12: 12 of 12 (`20270102T081113Z-2dcc2138b548-0c07`).
  - The contracts, the `dispatch` command, the API documents and the docs site: 12 of 12 (`20270102T073416Z-2dcc2138b548-5363`).
  - Deliveries, requests, issue lists, writes and round trips: 20 of 20 (`20270102T074319Z-2dcc2138b548-90df`).

**Not proven:**
- A running stack: none sets `DISPATCH_NATIVE_FOLLOWERS`, and none runs the read service yet.
- What a person sees: the pages do not read the new word yet. Their pull request brings it, with pictures of the running page.

**Open points for the review:**
- **The listener does not answer, but the presences can be read:** a claim on a hidden agent's issue gives 409 if that agent is live and 503 if it is not, so the caller can tell the two apart. This is older than the change.
- **The service's record hangs:** the read uses up the one second that an agent's page has to find the session. So the page of a live agent cannot connect until the record answers or fails at once.
- **A metric counts more:** at `DISPATCH_SESSION_DELIVERY=listener`, `envoy_dispatch_agent_replays_unanswered_total` also counts the pages that say `Connecting to the session` while the listener is away.
- **Two words for one state:** `GET /api/v2/agents` says `unresponsive` of an agent in its list whose presence is old, where `running-dispatch.md` says `unknown`.
- **During a roll to `on`** a list can still say `gone` of an agent that runs, until 5 seconds after the last process without the setting stops. `running-dispatch.md` says so.

## Contract change census

The searches ran over `packages`, `scripts`, `docs`, `skills` and `plugins`: `absence_unknown`, `AgentStatePage`, `PageOfAgentStateRow`, `NATIVE_FOLLOWERS` and `nativeFollowers`.

| Contract | Producers | Readers | What each needs |
| --- | --- | --- | --- |
| `absence_unknown` beside the items of `GET /api/v2/agents` and of `GET /api/v1/agents/states`, which is also served under `/api/v2` | `usecases/agents_v2.go`, `access/agents.go` | the command bar's list of agents (`going/going_agent_call.go`, `going/going_reads.go`), and the `dispatch` command (`envoy-client/src/dispatch-http.ts`) | both changed here. The pages pass over it and follow in their own pull request |
| `route_status_reason` can be `absence_unknown` | `core/issue_route_status.go` | the route controls of both issue pages (`issue-page/IssueRouteControl.tsx`, `issue/IssueHeader.tsx`), and the `dispatch` command (`dispatch-commands/render-issue.ts`) | the pages need nothing: they name `refilling` and treat every other reason alike. The command names the new reason since this change |
| The reason `absence_unknown` in the stored list of agents (`route_roster`) | `ListRouteRoster` | `RouteRoster.AbsenceUnknown`, and a process of an older release during a roll | changed here. An older process judges the row as it does today |
| The schema name `AgentStatePage`, which was `PageOfAgentStateRow` | the OpenAPI documents | `envoy-client/src/dispatch-http.ts` | changed here. The old name is left nowhere |
| The setting `DISPATCH_NATIVE_FOLLOWERS` and the input `nativeFollowers` | `infra/gcp/dispatch.go` | `cmd/dispatch/boot_config_features.go` | both are new here. No stack sets them |

**Rollout:** the image first, then the setting. An image that does not know the setting ignores it. Turn it on only once fan-out and the read service serve the stack.

## Verification

- **Each answer of the listener beside each record:** `TestAnOldPresenceFreesNobodyWhileTheReadServiceIsAway` in `internal/dispatch/envoy`. It has a row for a fresh, an old, a young and a missing record, and one with the setting off.
- **The claim, the issue and the lists through the API:** `TestNoClaimGetsFreeWhileTheReadServiceIsAway` in `api/tests/issuestate`.
- **A hidden holder that is live, has ended or is not known:** `TestARefusedClaimDoesNotTellWhetherAHiddenHolderRuns`, in the same file.
- **A record that does not answer:** `TestAListAnswersInsideItsLimitWhileTheServiceRecordDoesNot` in `internal/dispatch/envoy`.

Checks: `dispatch results --issue INFRA-9354`, at `f72898217c2a2e4418f8303e50461797adb91983`.
