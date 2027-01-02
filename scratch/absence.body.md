**Outcome:** An agent on Envoy's native path keeps its issue while the service that reports it as running is away. Dispatch says "unknown" of such an agent, and no longer gives its issue to another one.

**Chain:** #21129, which this stands on, is merged, so the base is `main`. Three pull requests follow: a small one on how often a list reads the service's record, the pages that show the new word, and the list of followers with native ones.

**Why:** Envoy's read service writes the presence of native sessions. While it is away, each presence grows old, and after 20 minutes Dispatch would take every such agent for stopped and free its claim, although it works. No listener knows better (INFRA-9354, `pa-native-absence`).

**Change:** the new rule is off by default and waits for the setting `DISPATCH_NATIVE_FOLLOWERS=on` (`nativeFollowers` in `gcp:Dispatch`).
- **No claim gets free by an old or missing presence** while the read service is away, and for 5 minutes after it is back. Another agent that claims the issue gets a 503 and can try again. A person can still take it.
- **A refused claim does not tell whether a hidden agent runs.** In that time an agent that may not see the holder gets the 409 that a running holder gives.
- **The state reads `unknown`** for each holder that is not live, on the issue, in the lists and for its route, with the reason `absence_unknown`. The filter for issues that an agent can take leaves such an issue out.
- **`GET /api/v2/agents` and `GET /api/v2/agents/states` say `absence_unknown: true`** beside their items in that time. The first lists the running agents alone, so an agent that Dispatch cannot judge can be missing there, and the word says so. In the command bar's list of agents, the holder of a claim that the list lacks then reads `unknown`, and not `gone`.
- **Who holds a role:** at `DISPATCH_NATIVE_FOLLOWERS=on`, an old or missing presence says nothing while Envoy's read service is away, and for 5 minutes after it is back. In addition to that decision, Dispatch's own read of who holds a role (`Direct.Role`) goes by the same rule. Without it, the holder would not count as running in that time, and its reply to a message for its role would be refused. Now the reply gets a 503 and can be sent again. The same test is red without it on the branch of #22988, in 16 cases (`20270102T112104Z-13532b4839f8-fb99`). Eight of them are here.
- **The `dispatch` command says it too.** `priorities`, `issues` and `read` call no claim takeable in that time. They print that Envoy can't tell right now whether the holder runs, that the claim may not be free, and to try again in a few minutes.
- **No list fails for it.** A list reads the service's record once and waits at most one second for it. A record that cannot be read counts as "not known", and one warning says when that begins.
- **`on` needs `DISPATCH_SESSION_DELIVERY=envoy`.** Without it the server, `config check`, `migrate` and the component refuse it and name both settings.
- **Also while the setting is off: an agent's registration that cannot be read.** Dispatch no longer takes it for an agent that nobody serves:
  - The agent's page says `Connecting to the session` in place of `Not answering`, and Dispatch asks again.
  - A stop answers `503 STREAM_UNAVAILABLE` in place of `409 AGENT_NO_ANSWER`.
  - The agent's history answers the same 503 in place of `409 AGENT_HISTORY_NO_ANSWER`, or of 200 with `supported: false`.

**Since the first review:**
- **Hidden holder:** the 409 above is new. Before, the 503 told the caller that the hidden agent was not live.
- **Slow record:** a list asked for the record again for each session, without a limit, so one slow read could fail the whole list.
- **One rule:** "not live, and nobody can tell" was written out in six places. It is now one method of `RouteRoster`, and the SQL of the issue lists follows it.
- **Second review:** the page still said `Not answering` where the registration could not be read, since its view named each failed connection "nobody serves it". It no longer does so there. The stop and the history, which the same change reaches, are named above and have a row each.

**Proven by:**
- **At this head:** RUNS-AT-HEAD
- **At `f72898217c2a`, the head of the second review,** which has `main` of 2 January, 09:13 UTC, merged in. Since then only the repair above was added, two rows and one test that repeated others were taken out, and comments changed:
  - `go vet` of each Go package that this changes, in five tag sets (`20270102T092430Z-f72898217c2a-d7a2`).
  - The shards of the API tests, among them claims, issue lists, agents, routes and what a limited reader is told: 38 of 38 (`20270102T092618Z-f72898217c2a-2519`, `20270102T093206Z-f72898217c2a-00de` and `20270102T093543Z-f72898217c2a-9158`).
  - The parts of the API tests that are targets of their own: 40 of 40 (`20270102T095027Z-f72898217c2a-72fa` and `20270102T095819Z-f72898217c2a-a503`).
  - The older message routes: 36 of 36 (`20270102T102428Z-f72898217c2a-a319` and `20270102T103215Z-f72898217c2a-5796`).
  - The walks over all routes: 36 of 36 (`20270102T103716Z-f72898217c2a-a5af` and `20270102T104247Z-f72898217c2a-6d71`).
  - The server process, all 24 shards: 24 of 24 (`20270102T102036Z-f72898217c2a-a221` and `20270102T102259Z-f72898217c2a-b002`).
  - The targets without a database, with the Gazelle and changelog checks: 47 of 47 (`20270102T100136Z-f72898217c2a-9add`).
  - The contracts, the `dispatch` command, the API documents and the docs site: 12 of 12 (`20270102T100501Z-f72898217c2a-07e9`).
- **At `2dcc2138b548`, before the last join with `main`.** No line of this change differs between that commit and `f72898217c2a`.
  - The targets without a database, with the Gazelle and changelog checks: 34 of 34 (`20270102T082528Z-2dcc2138b548-4be0`).
  - The server process, shards 1 to 12: 12 of 12 (`20270102T081113Z-2dcc2138b548-0c07`).
  - The contracts, the `dispatch` command, the API documents and the docs site: 12 of 12 (`20270102T073416Z-2dcc2138b548-5363`).
  - Deliveries, requests, issue lists, writes and round trips: 20 of 20 (`20270102T074319Z-2dcc2138b548-90df`).

**Not proven:**
- A running stack: none sets `DISPATCH_NATIVE_FOLLOWERS`, and none runs the read service yet.
- What a person sees: the pages do not read the new word yet. Their pull request brings it, with pictures of the running page.

**Open points for the review:**
- **The listener does not answer, but the presences can be read:** a claim on a hidden agent's issue gives 409 if that agent is live and 503 if it is not, so the caller can tell the two apart. This is older than the change.
- **The service's record hangs:** the read uses up the one second that an agent's page has to find the session. So the page of a live agent cannot connect until the record answers or fails at once. The small pull request that follows reads the presence first, which ends this.
- **A metric counts more:** at `DISPATCH_SESSION_DELIVERY=listener`, `envoy_dispatch_agent_replays_unanswered_total` also counts the pages that say `Connecting to the session` while the listener is away.
- **Two words for one state:** `GET /api/v2/agents` says `unresponsive` of an agent in its list whose presence is old, where `running-dispatch.md` says `unknown`.
- **During a roll to `on`** a process without the setting can still give away the claim of an agent whose presence is old. A list can still say `gone` of an agent that runs, until 5 seconds after the last such process stops. `running-dispatch.md` says so of the lists.

## Contract change census

The searches ran over `packages`, `scripts`, `docs`, `skills` and `plugins`: `absence_unknown`, `AgentPage`, `PageOfAgentResponse`, `AgentStatePage`, `PageOfAgentStateRow`, `NATIVE_FOLLOWERS` and `nativeFollowers`.

| Contract | Producers | Readers | What each needs |
| --- | --- | --- | --- |
| `absence_unknown` beside the items of `GET /api/v2/agents` and of `GET /api/v1/agents/states`, which is also served under `/api/v2` | `access/v2_misc.go`, `access/agents.go` | the command bar's list of agents (`going/going_agent_call.go`, `going/going_reads.go`), and the `dispatch` command (`envoy-client/src/dispatch-http.ts`) | both changed here. The pages pass over it and follow in their own pull request |
| `route_status_reason` can be `absence_unknown` | `core/issue_route_status.go` | the route controls of both issue pages (`issue-page/IssueRouteControl.tsx`, `issue/IssueHeader.tsx`), and the `dispatch` command (`dispatch-commands/render-issue.ts`) | the pages need nothing: they name `refilling` and treat every other reason alike. The command names the new reason since this change |
| The reason `absence_unknown` in the stored list of agents (`route_roster`) | `ListRouteRoster` | `RouteRoster.AbsenceUnknown`, and a process of an older release during a roll | changed here. An older process judges the row as it does today |
| The schema name `AgentPage`, which was `PageOfAgentResponse` | the OpenAPI document of `/api/v2` | nobody by name: it is the answer of `GET /api/v2/agents` alone | nothing. The changelog names it |
| The schema name `AgentStatePage`, which was `PageOfAgentStateRow` | the OpenAPI documents | `envoy-client/src/dispatch-http.ts` | changed here. The old name is left nowhere |
| The setting `DISPATCH_NATIVE_FOLLOWERS` and the input `nativeFollowers` | `infra/gcp/dispatch.go` | `cmd/dispatch/boot_config_features.go` | both are new here. No stack sets them |
| A stop (`POST /api/v2/agents/{session_id}/interrupts`) and the history (`GET /api/v2/agents/{session_id}/stream/history`) give 503 where the registration cannot be read | `acpview/relay.go` | the agent's page alone (`AgentConversationPage.tsx`, `useAgentStream.ts`, `useSubagentTranscript.ts`). The `dispatch` command and the plugins call neither | nothing. Both routes gave this 503 for a failed relay before. An older page shows the stop's error or says that it is not confirmed, and can read the history again |

**Rollout:** the image first, then the setting. An image that does not know the setting ignores it. Turn it on only once fan-out and the read service serve the stack.

## Verification

- **Each answer of the listener beside each record:** `TestAnOldPresenceFreesNobodyWhileTheReadServiceIsAway` in `internal/dispatch/envoy`. It has a row for a fresh record, an old one and one that gets no answer, and one with the setting off. `TestAnAbsenceIsKnownOnlyWhileTheServiceWrites` in `presence` has the limits of a record's age.
- **The claim, the issue and the lists through the API:** `TestNoClaimGetsFreeWhileTheReadServiceIsAway` in `api/tests/issuestate`.
- **A hidden holder that is live, has ended or is not known:** `TestARefusedClaimDoesNotTellWhetherAHiddenHolderRuns`, in the same file.
- **A record that does not answer:** `TestAListAnswersInsideItsLimitWhileTheServiceRecordDoesNot` in `internal/dispatch/envoy`.
- **A registration that cannot be read:** `TestAnUnreadRegistrationDoesNotSayThatNobodyServesTheAgent` in `api/tests/conversations` asks for the page, the stop and the history, beside an agent without a registration.

Checks: `dispatch results --issue INFRA-9354`, at the head of this pull request.
