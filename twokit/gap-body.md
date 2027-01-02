**Outcome:** a program that gets Envoy's messages through `envoy-follow` is told with a `gap` when messages of a topic can be missing, each time that topic comes onto its list.

**Why:** the old and the new version of a program can run together for a while. If the new one follows a topic that the old one does not, messages of that topic could be lost, and nobody told the program. INFRA-9590, found for INFRA-7057.

**Change:**

- **A topic that comes onto the list brings a `gap` after it.** The command hands it on once Envoy's answer shows the topic on the list, and tries again until the program answers with a 2xx status. At the first start of a program it stays at one `gap`, which Envoy brings itself.
- **A `gap` that the program has not taken comes again at the next start,** also after a hard kill. A start brings it whenever the program has handled no message since the start before it, or since its last change of topics. Envoy's read service already says what was handled last, and the library now passes on that message's number too. It also says so once where nothing was ever handled.
- **A copy that goes on after another one gets a `gap` too,** also where its own topics stand on the list as before. A list that stood only for a moment can have lacked one of them. The library now says when another copy has signed in since the last list that it took in.
- **The list comes before the messages.** The command hands on no message while the list holds a topic of another copy, or while the message came under a newer list than the one it knows. So no message reaches a program before the `gap` of its list, and an older copy takes nothing from the newer one. After 15 seconds of such a wait the command says `no message is handed on:` with the reason, and it goes on by itself as soon as the list is right.
- **A topic that Envoy puts off stops nothing.** Envoy's read service can wait with a new topic while it does not know which projects are private. The command goes on with its other topics, still takes the old version's topics off the list, and names the topic in its output after two minutes.
- **The command holds back no message for want of an answer for longer than a short time.** Each such wait for Envoy's read service ends after 30 seconds, which can become about 45 until the command looks again. Two can follow each other, so up to about a minute and a half. They are the wait for the list, for a word on a newer copy, and for a `gap` that is due. The command then says that messages can be missing without a `gap`, and hands on all that the library gives it. Until it has a word on newer copies it changes no topic, as before this change. A read service before release 104.0.0 never gives that word.
- **If Envoy keeps a topic that the command took off,** the command names that topic in its output and hands on its messages. Otherwise one such topic would stop the program for good.
- **A newer copy is no warning in the log any more,** only a line of information. `envoy-follow` already says it to the operator in its own words.
- **The guide** says when a `gap` comes, and tells the operator to let the old copy stop first.

Three points from the review of #22449 are in here too:

- The command decides with one exact rule whether a topic is its own, where a topic above it in the tree counted before.
- `mailservices.Read` takes only what it uses.
- The tests name `nativeclient.ChangedElsewhere` instead of repeating its text.

**Limits, which the guide names:**

- Envoy does not take a copy's change of the list: that copy goes on without it, and until Envoy takes the change it also takes the messages of topics that only the other version follows. When that version runs again, it can miss them without a `gap`.
- Envoy takes the change, but its answer gets lost, and the copy ends before it comes: the next start does not tell the program that earlier messages of a new topic may be missing.
- While Envoy's read service is away or does not answer, messages can stop until it answers again. None of these is lost.

**Cost:** a program gets one `gap` more, also where nothing is missing, at a start before which it handled no new message, and when an older copy goes on after a rollout that went back. After a change of its topics, its messages wait while the list still holds a topic of the other version, and then behind the `gap`. While nothing changes on the list, no message waits for it.

**Proven by:** @@PROOF@@

**Not proven:** nothing here ran against the deployed Envoy. The live tests start the command, NATS, Envoy's login and its read service on one machine.

## Contract change census

- **The body of a `gap` does not change,** only when it comes. Its producer is `envoy-follow`, and its readers are the programs behind it. The example in the guide already handles it. No program outside this repository uses the command yet: a code search for `envoy-follow` over every organisation that our App reaches finds this repository alone.
- **`nativeclient`'s word `last_handled` carries `LogID` and `LogSeq`,** and now also comes, empty, where nothing was ever handled. `envoy-follow` is the only host that reads it. The shared model of a session's mail, `sessionmailruns`, already accepts the empty word. Search: `git grep 'WordLastHandled\|ToldLastHandled\|last_handled' -- packages docs`.
- **`nativeclient.SessionNews` has a new field, `SignedInElsewhere`.** Only `envoy-follow` reads it. A host that leaves it out loses nothing that it had.
- **Rollout order: the read service first.** `envoy-catchup` should run release 104.0.0 or later before a program takes this `envoy-follow`, and this change needs nothing new from it. With an older one messages can be missing without a `gap`, a program still gets those of a topic that its new version leaves out, and a new program gets none. The guide and the changelog entry say so.

Checks: `dispatch results --issue INFRA-9590`, head `@@HEAD@@`.
