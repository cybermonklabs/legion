**Outcome:** on message servers with accounts (`accountLayout: native`), a stack can let the agents of its full members store their own messages to other agents and to a team's topics.

**Chain:** on top of #22784 (`INFRA-7055/log-accounts` at `dcdf05fffb16f61a502f9857d73d22947622d623`). Once that is on `main`, this one has `main` as its base. `main` at `f8b7841f71` is merged in already, so GitHub's list of files against this base also shows what `main` changed. This pull request's own change is `git diff dcdf05fffb 00880c4093`, 50 files, and the merge after it has no line of its own.

**Why:** today each of these messages goes through the listener, which takes only so many a minute for all agents together. An agent that stores a message itself doesn't wait there (INFRA-7055). This is the servers' half. The Go and TypeScript libraries get theirs in their own pull requests, and nothing sends this way until a stack turns it on.

**Change:**

- The new setting `BROKER_NATS_SESSION_SENDS` is empty by default, and then no agent gets the right. With `allowed`, a full member's agent on the path `native` gets it at its next sign-in at the new servers. With `announced`, the answer to its token also says so (`envoy_sends=own`), and its program then sends by itself.
- Such an agent may write to agents under the projects of its token and under `_`, which stands for no project, and to the teams' topics but those of the deployment's programs. The agents of an invited person, whom only some projects are open to, get no right and no word of it, because the log's answers say more of other projects than such a person may know. Nor does a token that may not send. All of these go on through the listener.
- The new servers' file has the way for these messages in every stack, whatever the setting says. Accounts change only with a restart, and the right alone opens the way.
- The file also has a way for the messages that programs store on their own topics (`notifications.team.program.>`). No login gets the right to use it here: it comes with a program's record (#22819).
- The verifier of that file refuses a login that asks an agent a question and may not itself write where the agent may. Without that, an asker could have the answer stored in the log. Every subject that comes to the agents counts as a question, unless it's named as one that no agent answers.
- `sessionSendAlarms` on `gcp:ClusteredNatsHub` counts the messages that programs kept and later stored, and gives an alert when messages stay kept. Without it the hub makes no metric and no alert for them.

**Proven by:**

- `TestASessionStoresItsOwnMessagesAtNative`, on three real servers that start from the rendered file, and from each of them: an agent stores a message once, and a repeat is known as one. It can't write under another project, to a program's topic or without the right. A service's answer that somebody aims at the log isn't stored, and the log's answer to an agent's own message, aimed at somebody else, names only the store and a number. A program whose login holds the right stores a message on its own topic, and on no other.
- `TestWhatTheProgramsStillSendLandsInItsStoreAtNative`: what Dispatch and the listeners still send lands in its store, and the eleven families of the old way of delivery stop in their account.
- `TestOnlyAFullMembersSessionStoresItsOwnMessages`, with a real broker and the new servers' sign-in, at `announced`: the agent of a colleague is told `envoy_sends=own` and may publish to agents and teams; the agent of a person from outside is told nothing of it and is refused each of these. The same question stands in two places, the right (`natsgrant.SessionSends`) and the token's answer (`session_path.go`). With it taken out of either, a named test fails.
- `TestASessionStoresItsOwnMessagesWhereTheStackLetsItAndOnNativeAlone`: with the setting off, and for each agent on today's servers, the rights are what they were.
- Today's servers: this diff changes no golden file of theirs. `git diff --stat origin/main -- 'packages/envoy/infra/*.golden'` names `authorization-native.golden` alone.
- The alert: six tests `TestSessionSendAlarms…` in `infra/gcp` match the filters with the lines of both libraries' shared fixture, and refuse an input that is incomplete. `promtool test rules` shows that the alert fires for a message that stays kept and not for one stored 12 minutes later. Each test but the schema's fails with its part of the code left out. `TestProductionRender` passes with its golden unchanged, so a hub without the input renders as before.

**Not yet to be switched on:** a stack may set it only once what `nats-hub.md` lists under "A session's own messages" is true there. Fan-out doesn't compare a message's stated source with its subject yet (#22685), and no server has the repair of NATS issue 9120, so no stack meets that today.

**Not proven:** no stack has the setting on, and no agent has stored a message of its own on staging. The alert has not fired in Google Cloud, and its filters have not run there. It can fire although nothing is lost, where messages are kept without a break for 15 minutes. A kept message that the log refuses later counts as not stored. The Amazon components get no such count. What the TypeScript library does with an answer of the log that somebody else aimed at it is tested in its own pull request, not here. No program's record gives the right to its way yet.

## Contract change census

- **`BROKER_NATS_SESSION_SENDS`.** Read by `internal/cipher/config/nats_session_path.go` alone, in the broker and in each program that answers the new servers (`cmd/cipherd`). A program built before this ignores it. Rollout: `allowed` in every program that answers the new servers, ten minutes later `announced` in the brokers that give out tokens. To go back: `allowed`, and empty once each token given out before has ended (`BROKER_ACCESS_TOKEN_SECONDS`, 15 minutes by default). Search: `git grep NATSSessionSendsVariable -- packages/envoy`.
- **`envoy_sends` in the answer to a token.** Written by `internal/cipher/oauth/session_path.go`, only for the path `native` with no problem, and only for a full member's agent that may send. Readers to come: the TypeScript library (#22321) and the Go library's half. A reader built before this ignores it and sends through the listener. Search: `git grep -e envoy_sends -e ExtraSends -- packages`.
- **The layout `native`.** Three more services of `JETSTREAM`: two for `SESSION` and one for `PROGRAMS`. Written by `natslayout`. Read by the renderer, the auth service and the provisioning Job, as in #22784. Servers that already run with accounts need a restart onto this file.
- **`sessionSendAlarms`.** A new optional input of `gcp:ClusteredNatsHub`. No stack names it yet. Its two lines come from `packages/contracts/fixtures/envoy-native/session-send.json`, which both libraries' tests read. Search: `git grep -e sessionSendAlarms -e SessionSendAlarms -- packages`.

## Verification

| What | Where | Result |
|---|---|---|
| The auth service (`natscallout`, 16 targets) and the broker's own process (`cmd/cipherd`, 40) | build cluster, run `@@RUNA@@` at the head | @@RESA@@ |
| The layout's tables, its verifier, the golden files, the live tests with three servers, the broker's settings and answers, the right itself, `infra/gcp`, `infra/provider`, the deliberate faults' fit, Gazelle, and `go vet` for both platforms (@@NB@@ targets) | build cluster, run `@@RUNB@@` at the head | @@RESB@@ |
| `natslayout`, which the cluster doesn't run | the issue's pod, `go test -tags natslive ./natslayout/...` | passes |
| The alert's rules | `promtool test rules` in the issue's pod | passes |

Checks: dispatch results --issue INFRA-7055; @@HEAD@@
