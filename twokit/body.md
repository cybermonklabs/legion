**Outcome:** a new version of a program can start before the old one has stopped: only the newer copy of `envoy-follow` hands on messages and changes the list of topics.

**Why:** two copies of a program share one list of topics and one place in it (INFRA-9590, for INFRA-7057's [page on following from a program](https://dispatch.theorem.dev/issues/INFRA-7057/artifacts/programs-follow-md)). What the older copy confirmed never reached the newer one, and each could undo the other's list. Since #22155 Envoy says whether a newer copy runs, and the command now asks.

**Change:**

- **The older copy stands back.** It asks Envoy before each POST, and a word of the last ten seconds counts. Once it has heard of a newer copy, it hands on nothing until Envoy says that the newer one has ended.
- **It says so and ends.** Its output names the newer copy, and after ten minutes it ends with the status 1. If the newer one ends before, the older one goes on. A copy that is killed counts as running for five more minutes.
- **The list belongs to the newest copy.** An older one changes nothing in it. After the newer one has ended, the older one compares the list with its own topics once more. A topic that Envoy has ended with a reason stays ended.
- **Without an answer from Envoy** a copy still hands on messages of its own topics. It keeps a gap, a message of another topic and every change of the list until Envoy answers, and says so after two minutes.
- **The command names its commit to Envoy,** the same one as on its connection to NATS, in place of `devel`. So an operator sees which of two copies is which.

**Chain:** #22109, then this. Until #22109 lands, its branch is the base of this pull request. It does not need #22411, the sign-in.

**What can surprise you:**

- **Messages can come twice at a change of copies.** In the first ten seconds both copies can hand one on. After a newer copy has ended early, the older one hands on again what it still held. The page says both.
- **The read service goes first.** With an `envoy-catchup` older than #22155 the command follows no new topic, and says after two minutes that Envoy does not answer. The page and the changelog name that order. No program runs the command yet.

**Also here, from the review of #22109:** the last line of the output is no longer lost at the end; a list of topics that is too long ends with the status 2, as the page says; a reader of the output that has gone away no longer ends the command; the package says what the gap of missing mail lacks; both live tests take the record of compared lists from `internal/testnats/ownmail`. And from the review of #22155: `presence.NewerProcess` lists the keys again before it calls a record unreadable, since the record can have expired in between.

## Verification

| What | Where | Result |
| --- | --- | --- |
| Two real copies on real servers. Each message reaches the program, from the change on through the newer one alone. The list stays as the newer one made it. The newer one is killed, and the older one goes on with its own list | `cmd/envoy-follow:follow_live_test`, `TestFollow_AnOlderCopyStandsBackWhileANewerOneRuns` | @@RUN@@ |
| The command goes on where nobody reads its output | the same, "a program gets its messages also where nobody reads what the command says" | @@RUN@@ |
| Each of Envoy's four words against seven kinds of items, the ten minutes, the list, the gap, no word at all | `cmd/envoy-follow/follow:follow_test`, `TestNewerCopy_…` and `TestTopicList_…` | @@RUN@@ |
| A record that expired between the two reads | `presence`, `TestANewerProcessThatIsListedAndCannotBeReadIsListedAgainFirst` | @@RUN@@ |
| The library's live tests, with the shared record of compared lists | `nativeclient` | @@RUN@@ |
| 18 planted faults, each against the tests of its package | build cluster | @@FAULTS@@ |

In the live test Envoy's clock moves six minutes ahead after the kill, in place of a wait. So it shows that the older copy goes on once Envoy says so, and not the five minutes themselves: those are the read service's, tested in #22155.

## Contract change census

| Contract | Writers | Readers | What they need |
| --- | --- | --- | --- |
| The heartbeat's question for a newer copy, and its answer (#22155) | `envoy-follow` asks from now on | the read service, `envoy-catchup` | a release with #22155 before the programs take this command |
| Output of `envoy-follow`: three new lines, and the status 1 after ten minutes | the command | people, and whatever starts the program again | nothing. The page's table names the lines |
| Status 2 in place of 1 for a list of topics that is too long | the command | whatever starts it | nothing |
| `plugin_version` of a program's presence: `legion@<commit>` in place of `devel` | the command | operators | nothing: it is a text that no code compares |

Searched: `NewerCopy`, `NewerWanted`, `NewerProcess`, `PluginVersion` and `envoy-follow` in the whole repository.

**Order of the rollout:** the read service, then the programs.

**Proven by:** the runs above, at the head named below.

**Not proven:** two copies at a deployment's own Envoy. And which copy is newer comes from the clock of the machine that started it. So where the clocks of two machines differ by more than the time between the two starts, the older copy can win. No test shows that case.

Checks: `dispatch results --issue INFRA-9590`, head `@@HEAD@@`.
