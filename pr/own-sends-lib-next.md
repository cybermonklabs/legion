**Outcome:** a Go program that takes part in Envoy through `nativeclient` can store its own messages to agents, teams and roles, and hears how each one ended.

**Why:** today each of these messages goes through the listener, which takes only so many a minute for all agents together (INFRA-7055). The servers' half is #23062. This is the Go library's half. The TypeScript library has its own in #22321.

**Change:**

- `nativeclient.Session` has `SendToAgent`, `SendToTeam` and `SendToRole`. Each returns at once. The session keeps the message, tries it again after each pause and over each new connection, and says at the end whether it's stored or refused for good. Where a message can't go out at all, as one to a role in a program without roles, the log says why, once for each connection.
- `CloseSends` takes no more messages and gives the kept ones up to 11 minutes. It returns those that are not stored, so that the program can send them in another way.
- The session sends this way only where the answer to its token says `envoy_sends: own`. Otherwise the caller gets `ErrNotOwnSends` and uses the listener as before. `cipherclient` reads that word, also from a token file.
- One question decides whether a session stores its own messages: is it a full member's, and may its token send? The servers' right, the word in the token's answer and both kinds of message ask it, in Go and in TypeScript (`StoresOwnSends`, `storesOwnSends`). Before, the library still formed a message to an agent for an invited person's agent, and the servers refused it.
- The guide for a stack (`nats-hub.md`, "A session's own messages") has the conditions that #23062's review found missing, and steps for the way back.
- A goodbye of a program spares the presence of the program that started after it under the same id. Before, a late goodbye removed the new one's presence, and the agent looked gone until its next heartbeat.
- After a hand-over whose ends had no answer in time, the end of a session's list goes again at once when the connection is back. Before, its next try could come only after the connection had closed.
- Dispatch's live view of an agent takes only messages of the agents' stream (`v: 1`). Who stores a message names the address for the log's answer, and can name another agent's view. Before, Dispatch took such an answer as a sign of life of that agent.

**Proven by:**

- `sends_live_test.go`, on three real servers of which one answer is lost: the message goes out again and is stored once. Under a session's real right, a message outside the right is refused, and so is one that the role service answers with 403.
- The 30 tests `TestOwnSend_…`: repeats, pauses, a full store, one lost project and a second one, new rights and rights that can't be read, the limits of a message and the closing.
- `TestOwnSend_NobodyCanTellWhereItsAnswerIsAwaited`: the same message, played twice at the same times, waits for the log's answer at other addresses. So nobody can aim a false answer at it. With an address made of the message's name and the time, this test fails.
- `TestALateGoodbyeSparesTheRecordOfTheNextProcess` and `TestAGoodbyeSparesARecordThatComesWhileItRuns`, on a real server.
- `TestSessionMail_SU18_TheEndsGoOnAfterTheReturn` now wants the try that gets an answer.
- `TestALiveViewTakesOnlyFramesOfItsProtocol`, on a real server: the log's two kinds of answer and five other texts sent to a view don't reach it, and the agent's own message does. Without the check, the log's answer comes first.
- 32 deliberate faults, one at a time, in the sends, the token's word and the goodbye: each makes at least one named test fail.

**Not proven:** no program sends this way yet, and no stack lets one. A host, such as envoy-agent, must set `Rights.OwnSends` from its token and call `CloseSends` before it ends. Messages are kept in memory alone, so a program that is killed loses those that are not stored. A goodbye that is heard only after the new program's first heartbeat was stored still removes that presence until the next heartbeat.

**Chain:** on #23062, branch `INFRA-7055/own-sends-right` at `ff029e8368bffcb62200aa6c2c7594af687844dd`. #23062 itself is on #22784.

## Contract change census

- **`presence.End`** has a new argument: when the goodbye was heard. Its only caller outside tests is the read service (`internal/catchup/heartbeat.go`). Tests call it in the Envoy module and, in another module, in the daemon's `close_scratch_dispatch_test.go`; all of them give the time now. It now reads the record from the store's leader first, which the service's right already allows (`natsgrant/catchup.go`). Search: `git grep -n 'presence\.End(' -- packages`.
- **`envoy_sends` in the answer to a token and in a token file.** Written by the broker (#23062). Read here by `cipherclient`. A file or an answer without it means no. Search: `git grep -e envoy_sends -e OwnSends -- packages/envoy`.
- **The form of a session's own message** (`listenerwire/native`, `packages/contracts/src/envoy-native-session-send.ts`). A message to a role whose delivery mode cannot be read is now refused at once, in both languages, by a new case of the shared fixture. Before, the holder refused it later. No released program sends this form yet. A message to an agent is refused at once (`not_allowed`) for a session that isn't a full member's, as one to a team was before. `MaySendToTeams` and `maySendToTeams` are now `StoresOwnSends` and `storesOwnSends`. Search: `git grep -in 'maySendToTeams' -- packages` finds nothing any more.
- **`envoy_sends=own` in the token's answer** is left out for a token whose rights the broker cannot write down (`oauthwire.StatedRights`). Before, such a token said so, and the new servers refused its session.
- **What a live view takes** (`agentstream.<session>.frames`). Dispatch's page already dropped a frame whose `v` isn't 1, but the server counted it as the agent's. Each sender writes `v: 1`: the Oh My Pi plugin, the Claude Code plugin and the test stand-ins. Search: `git grep -n -e 'agentstream' -e 'AgentStreamFramesSubject' -- packages`.
- **`nativeclient`'s API.** `Rights.OwnSends`, `ErrNotOwnSends`, `ServiceError`, `OwnSend` and the four calls are new. Nothing that a host calls today changes. Rollout: in any order with the brokers.

## Verification

| What | Where | Result |
|---|---|---|
| `nativeclient` (17 targets), the read service's `internal/catchup` with real servers, Gazelle, and `go vet` for both platforms | build cluster, run `20270102T083014Z-65b25273352b-3197` at `65b2527335` | 50 of 50 pass. Since then part 2's shortened test came in, and one test here |
| `nativeclient`, the mail's contracts, the read service, the broker's sign-in, the lists of TypeScript and Go, and Dispatch's conversation and agent pages (118 targets) | build cluster at `7546df77bd`, runs `20270102T102638Z-7546df77bd85-b1e7`, `20270102T102630Z-7546df77bd85-9777`, `20270102T102630Z-7546df77bd85-c0a5`, `20270102T102630Z-7546df77bd85-30e6` | 111 pass. One failure was real: `internal/contracts` named a sender that isn't a full member. `31abe24d85` repairs it, and the package passes there in the issue's pod. The other six are Dispatch page tests that ran out of their 60 seconds beside 50 others. In two small runs at the same head, `20270102T105034Z-7546df77bd85-c264` and `20270102T105032Z-7546df77bd85-a578`, all six pass |
| The auth service, `natsgrant` and the live sends on real servers (122 targets) | build cluster at `7546df77bd`, runs `20270102T102708Z-7546df77bd85-61b1` and `20270102T102708Z-7546df77bd85-638f` | all pass |
| After the review: the repairs of a second lost project, of a send that fails without a word, and of the daemon's test | build cluster at `2443567707`, runs `20270102T112548Z-2443567707b7-6da2` and `20270102T113133Z-2443567707b7-d7b4` | first run: 30 of 30 targets pass: `nativeclient`, fan-out's test client, `presence`, Gazelle, and `go vet` of both modules, which compiles the daemon's tests. Second run, of `TestSignedDirectCheckTellsTheOriginalArchitectWhatStillLacksAPass` alone: it passes in each of the 110 shards of `daemon_test`. Six small targets, which don't hold this test, fail when told to run it, since they have no database or role service |
| The deliberate faults | the issue's pod, `go test -overlay` with one fault at a time | each one fails a named test. 12 ran at `54a7e9ed4a`, where the same tests pass without a fault. The others ran on earlier states of this branch and were not repeated |

Checks: dispatch results --issue INFRA-7055; 2443567707b7930e49f4e090b3ca6d1ab9bc85fe

