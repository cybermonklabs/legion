# Pi Envoy architecture

`@sjawhar/pi-envoy` is the Oh My Pi plugin every session loads: the Envoy tools, delivery of the session's messages from the Envoy listener, the `dispatch` command, and the Dispatch context it adds to model requests.
A Legion pane also loads `@sjawhar/pi-legion`, which reaches this plugin only through the interface `packages/pi-shared/ARCHITECTURE.md` describes, with the rules both plugins follow.
claude-envoy is the same design for Claude Code.
`AGENTS.md` has the rules for working here.

## Parts

- The extension: the session's registration and role state at the listener, inbound delivery, a person's turns from Dispatch, and the model-request context.
  It publishes the plugin interface from its factory.

- The `dispatch` command: a second bundle of `@legion/envoy-client`'s CLI, on the session's `PATH`.
  The extension registers no Dispatch tool, so every host reaches Dispatch through one executor.
  While that command's settings, read in the agent's shell, set Dispatch up, the extension refuses each call to Oh My Pi's own `ask` tool, from the main agent or a subagent, before a question shows, so an agent asks a person through `dispatch ask` alone.
  It reads those settings at each `ask` call.
  Dispatch that is set up and broken, such as a credential command that fails or a file that does not parse, still refuses the tool, and the refusal sends the agent to its reply when `dispatch ask` cannot post the question.
  The tool runs when the settings leave Dispatch off, and while the session has no id, since the command cannot run then.
  It leaves the tool in the list the model sees: the host has no single step that takes a tool out, and a read of the list followed by a write can lose another tool whose registration is pending.

- The session's way to Envoy (`src/session-way.ts`), which is there only for a start that names the native path.
  It opens `@legion/envoy-client`'s session transport over the records of the open session, and the broker decides with each token whether the relay or the library carries the session's mail.
  `src/mail-harness.ts` is what the mail host asks of Oh My Pi, and the shared native registry stands in the place of the listener's client for the topics and roles.
  A start without a server for the native path has none of this and takes its mail from the relay (`relayAlone` in envoy-client's `src/host/transport-path.ts`).
  The native build that the extension takes (`releasedNative`) also says whether it asks Dispatch for removed subscriptions and reports them (`removalRequestsAndReports`), and without that the session names only the relay.

- The check-in reminders (`extensions/check-in-reminders.ts`): the timer of `@legion/pi-shared/check-in-timer` for the Dispatch check-ins that name the session.
  It runs in the terminal user interface of Oh My Pi.
  A session that Legion launched (`LEGION_ROLE`) or manages starts no timer, and neither does a subagent.
  Where the machine has a broker route, each Dispatch call carries the session's own broker token, bound to the session that the timer serves, also when `envoy.json` holds a token: a shared or personal token cannot see a check-in in a project its holder cannot read.
  A checkout's own server and token stay as they are.
  Without a broker route the calls carry the written token, and each record names the session as its actor, so the timer reminds of each check-in that token can see.
  At a due time the reminder reaches the agent as an aside that starts or joins a turn, so it arrives during a running turn.
  It takes its delivery from the card wake (`src/card-wake.ts`), as an Envoy card does, so a reminder that the host files with no turn gets the same hidden wake.
  The timer serves its session only while the host's own session is that session, so a reminder that Dispatch records after the host has moved on, before the switch reaches the plugin, goes to no agent.
  A `check_in.changed` event for the session, taken before the card step renders or drops it, and each new connection to Envoy make the timer read the check-ins again; neither shows a card or reaches the model.
  `extensions/envoy.ts` only builds it and calls it from its session, inbound and connection steps, so the Dispatch plugin can take it over when the plugins split.

## Invariants

- A person's direct `!` line runs in the terminal session's directory with Oh My Pi's shell configuration.
  The shared runner checks the session before and after saving the start.
  A launcher session leaves execution to its launcher.
  The person can get the reply while Oh My Pi queues the report for the next turn.
  Queuing the report starts no turn.
  Stopping a model turn leaves the command running.
  A timeout or session shutdown stops its process group.
  Shutdown waits for the session's outstanding replies within the existing shutdown deadline.

- On the native path the session's topics are the list that its records hold, and the listener hears of no topic, role or session.
  A person's unsubscribe goes to Envoy there, and Dispatch hears that it is carried out once Envoy has answered.
  The plugin follows neither the session's own address, a task subagent's address nor a role there.
  The list that a move brings over from the relay names the session's own address too, and Envoy refuses only the direct names of other sessions.
  The records do not say who a topic is for, so the entry `envoy-borrowed-follows` in the session file names the topics that are there only for a subagent or a role, and a move to the relay leaves them out of what the session itself follows.
  The plugin saves that entry before such a topic goes into the list.
  Without a list yet, a start takes the open follows as the session's own on either path (`unlistedFollows`).
  A relay saves them as its list before it registers them, since the listener's answer closes them.

- One session has one way at a time, and only one path of it is open.
  Before a change of conversation the old session's way stops and its records are read once more.
  The change does not wait for records that do not answer, and then they are no longer the program's own: the session's saved file is read in their place (`savedView` in `src/session-way.ts`).
  A heartbeat during the change can open the old session's way again, and then what that opening read stands for this read.
  A new conversation names the session that it replaces, which ends once the new one has its mail; a resumed one names none.
  The conversation itself keeps that name from its first moment (`envoy-replaced-sessions`), since the program can die before the session's record has it, and the next start then finds the mail by it.
  The record of a session that it replaced is read through the session's own storage (`recordBeside`), since a session pod keeps its conversations in a database and has no file of them.
  By it a new session also names the one before it where that one has no way any more at the change: a heartbeat between the two events of the change had closed it, or its records had not answered yet.
  A role stays with the session when the program ends, since the same session can come back for it.
  Mail of the session that a new conversation replaced, and mail of a topic that no subagent takes, shows in the conversation itself.
  A resumed conversation replaces none, so it puts mail for another session's own address off.

- Whether a message is a repeat, handled or stopped is the mail host's word on the native path: the plugin shows, types and runs what it is given.
  A shell command whose start is being saved as the path moves, in either direction, runs where it began: the copy on the other path waits for it, and its person reads one answer.
  Where the path moves before the relay's side has carried a person's message out, the native copy carries it out, and the relay's side tells the person nothing: only a session that was left or ended tells of it.
  A card or a typed message that still waits in Oh My Pi from an earlier path of the session is taken over where it waits (`UnwrittenFrames.adopt`), and is not handed in again.
  A person's message is taken over before Dispatch is asked for it, and only with the same words: a corrected text is a message of its own.
  A command that the relay's side typed runs there, and the native copy waits for its end (`keepTypedCommands` in `extensions/envoy.ts`).
  As the path goes back to the relay, native takes back what Oh My Pi has not begun and ends the rest itself, and the relay's copy waits for that end before it does anything.

- On the native path, and on the relay for what came on the native one, the records decide what a person hears of a Stop (`untoldStops` in pi-shared's `src/stop-told.ts`).
  A message that Oh My Pi took and did not show ends as `stop-not-known`, and its person is told at once, or at a later heartbeat or start while Dispatch does not answer.
  A withdrawal from an earlier opening of the session that Dispatch does not show is told at the next opening.
  A withdrawal that this run saves is not told, since the answer to the Stop names each message whose newest attempt it took back; one whose message that answer gave as not known is told (`unnamedStops`).
  A message to a session that this one replaced is in neither: the mail host tells its sender itself, with the plugin's words (`stopWords`).
  Only a Stop asks Oh My Pi for what the running turn has taken (`forInterrupt`), since it ends that turn in the same step.
  A card that Oh My Pi keeps at a take-back is not handed to it again: its place is given back at a heartbeat while the session is idle.

- Registration and role state change only inside `src/registration-state.ts`: through its two serial queues, reconcile passes and role moves, or through a named operation it makes on purpose outside any queue, such as `refreshRegistration`.
  Each queued step goes through a handle that refuses it past the deadline or once its session is no longer open, so a pass the host left writes nothing.
  A role claim that is still on its way at the deadline of its move is cancelled, and the next claim goes out only once it has ended; the queue's other steps do not wait for it.
  A cancelled claim may have landed, so its role is recorded as a hold that a later pass confirms or hands back.
  A pass hands back a role that the process gave up under a session it has left once: after a failure it only watches that hold, and a later pass claims the role once the listener has freed it.
  The watch ends once the listener has dropped the left session, which nobody keeps alive, and the next claim wins; once the listener names another process for that hold; once the agent calls `envoy_role_set`; or once the host returns to the left session, which hands the role back again.
  While another process keeps the left session alive and the hold names this process or none, each heartbeat claims and looks again without an end, and the time of the hold (`last_seen`) tells nothing, since it changes for the same process too.
  A claim that the listener refuses for such a session hands the role back itself and asks once more.
  Registration and delivery state belong to the open session, which may change during any `await`.
  In a reconcile pass or a branch that spends a person's delivery attempt, read `sessionOpen` again after each `await` (`src/registration-state.ts`).

- A role goes on over a move only into a fork of the session and from there back: a new session registers no topic of it, also where the role was only recorded and its claim had no answer yet.
  `envoy_role_set` claims for the session that called it, so a call whose turn comes after a move to another session claims nothing.
  A grant that comes after a move to a session that does not continue the one that asked opens no topic of the role, and the next pass hands it back.
  While the host has moved and the plugin has not taken the move in yet, nobody knows whether the new session continues the old one, so the grant goes along.
  Where the switch handler takes the move in, `endUnwantedRole` decides before the new session registers.
  Where a heartbeat takes it in first, `settleRole` decides, and only after the registration, so the listener can name the role's topics for the new session for a moment.
  A grant that comes after a move away and back answers a visit that has ended: the next pass hands it back, unless the session's records name the role.
  A role that the listener answers to hold for another session of the lineage, as after the return from a fork, is booked on that session, so a hand-back names the session that has the claim.
  The process keeps the number that the listener gave the last claim it granted for a role, and the hand-back of that claim names it, also at a stop (`src/hand-back-ledger.ts`).
  It forgets the number before each claim of the same role and session, since a claim whose answer is lost can have a newer one, and a hand-back under the older number would leave that claim standing.
  Until an answer brings a number again, a hand-back of that role and session names none.
  Each claim counts as one that may hold its role from its send until an answer settles it, or until it is known that it never reached the listener.
  So a role that ends before its claim is answered, at a move or at a stop, is handed back too.
  The stop hands back at once every role that the process still holds or owes, also one whose hand-back is on its way, and a role whose claim is on its way once that claim has ended, within the stop's own limit.
  A hold whose hand-back got no answer is not taken back without a call: the pass claims the role again, and that claim first repeats the hand-back.
  Each hand-back names the process that gave the role up, and the listener frees only that process's claim, so a session id that another process has resumed keeps its role and the refusal stands.

- Every registration goes through the extension's one `registrationLane` (`packages/envoy-client/ARCHITECTURE.md`).
  A pass's registration is checked against its pass each time it is sent, so a pass that may no longer act sends nothing.
  Each pass and its inbound-open state belong to the lane's visit, not the session id, so leaving and returning to an id reopens its relay and cannot revive an old pass.
  A subscribe tool owns its visit's topics and registration answer; only state-only callers can move to another visit.
  `envoy_list` fails where a move overtakes its read, since the row and the followed topics would then belong to two sessions.
  A tool follows its new topics at the call, tagged with its visit until a registration of that visit carrying them is accepted or the tool answers that its own one failed; the session-id change undoes every tagged topic in the same synchronous step, before the next visit's first registration reads the followed set.
  The session's records name a new follow before its registration is sent, so neither a crash nor a failed registration loses it.
  A follow of a topic that the process follows already is saved too, always: another process of the session can have ended the topic, and this one reads only its own copy of the transcript.
  The whole relay position is saved with it: the other process's position no longer names the topic's first time, and a topic that a role left behind has its time there alone.
  A change of session saves the list without the topics that are still tagged, so returning to a session restores only a topic that the tool's answer named.
  The same save names the topic as an owed unfollow, unless a role or a notice still holds it: the registration can land after a restart, and the next start then takes the topic off the row again.
  When another extension cancels that change, the list gets the topic back and owes nothing for it at the end of its tag, also where the registration failed, since the session goes on following it.
  If the process dies between the cancelled change and the follow's answer, the topic is lost: the saved list does not name it, and the next start takes it off the row.
  An unfollow that the agent makes while the session opens is saved as a change of the saved list before its call, since the session does not follow those topics yet.

- A change that the agent makes to its followed topics counts in the session and at the listener without its save: the wait for the save ends at `FOLLOW_SAVE_WAIT_MS` or at a Stop (`src/follow-saves.ts`), the save goes on in the order of the changes, and the tool's answer says that a restart can undo what is not saved.
  Oh My Pi writes only into the session that it has open, so a change that waits for an earlier save is handed over before a switch, before a branch and at the end of the process (`leave` of the delivery ledger), and each of the three waits at most `SHUTDOWN_SETTLE_MS` for it.
  Where the records of the session never opened, nothing is saved, and the answer says the same.
  A person's unsubscribe counts only once it is saved.
  A change of a topic first waits for the change of it that is ahead in the same queue, so its answer can take longer than that limit.
  A Stop ends this wait too: the tool then answers that it changed nothing.
  The session's follows have one queue; its unfollows, a person's unsubscribe and each change of a task subagent share the other.
  A follow by the agent after an unfollow starts anew, also while the listener has not confirmed that unfollow, so it shows no message from the time between them.
  A person's unsubscribe and the registrations wait for each other at the listener, since a registration that was sent first can still name the topic.
  A task subagent whose follow it ends gets a notice in its own conversation, since only the process knows that follow.
  What it ends there is decided by the names that the subagent asked for, not by those of the session.
  The time of that follow also decides: one that the subagent asked for after the request stays, and so does one that it asked for again.
  A newer follow that only waits for its turn keeps no topic, neither the session's nor a subagent's: the request ends the topic, and that follow starts it anew at its turn.
  A topic that the session itself asked for after the request stays out of the saved removal, since the saved unfollow would end that follow too.
  A task subagent's topics and private address and the topics that a resume or Dispatch takes away wait under the same limit, since each wait keeps the next change of its topic waiting.
  What a tool takes back after a failed registration has only what is left of that tool's limit.
  A session this process left keeps its role topics at the listener, where the posts stored for it wait until it runs again and learns who holds the role, and the session the process moved to is owed none of them.

- The start of a session, and a switch of the host to another session, wait for their reconcile pass only until the pass releases them (`releaseStart` of the pass's handle, `src/registration-state.ts`).
  Oh My Pi runs the next plugin's `session_start` and takes no Enter until this one returns, and it awaits `session_switch` the same way.
  The pass releases them when the read of the session's records first yields (`RecordLoopSlice`, `src/host-records.ts`), and when its own first NATS dial fails and is dialed again.
  A journal small enough to be read in one slice never yields, so its start still waits for the whole pass.
  The extension tests' harness gives that slice no spent time unless a test paces the read, so a slow machine does not end a start early or hold a read on the test's clock.
  A redial of another dial, such as the one that opens the relay subject again, does not end that wait.
  The redials of a refused connection can take the pass's whole dial budget, 25 s.
  The pass goes on after the start: it registers once a redial connects, and each later pass, such as the Legion plugin's claim, waits behind it in the queue, so a start that waits for that claim still waits for the redials.
  Where the start's session is open when the pass ends, also after the host left it and came back, the pass tells it when it gave up and tries again every 15 s; where another session is open then, the pass tells neither session anything and does not try again.
  A pass whose own first dial opens keeps the start waiting for the whole pass.
  A switch of the host that keeps the session id waits behind a pass that still reads the records, since the queue runs one pass at a time.
  A switch to another session id closes the records that are still read for the session it leaves, so its pass does not wait behind that read.

- While the records of a session are read, the plugin takes in no mail for it: the relay, or the session's way to Envoy where the start names the native path, is made only after the read.
  An Envoy tool called once the read has released a start or a switch waits for the read, ends with the call's abort signal, and refuses where the read fails or has not ended after 30 s, since a tool can change the follows that the takeover writes.
  On a start that names the native path that tool waits for the start of the session's way too, under the same limit, and answers that there is no path yet where the read has ended and the way has not started by then.
  The way counts a session as new by what its journal held when the read released the start, since the first run can begin before the way opens.
  A follow that waited so counts from when the tool was called, so a person's unsubscribe from the time between ends it.
  A tool called before that release, or during a read of another pass, such as the heartbeat's after the relay closed, does not wait for it.
  A run that starts meanwhile writes its first entry after the read, and every other read or write of these records waits for it too.
  A session switch or a closed record runtime ends the read and its takeover at the next slice, and a write checks both directly before the host appends its entry.

- A topic leaves the listener's row by one path, `releaseAtListener` in `extensions/envoy.ts`, and what is owed until the listener confirms it lies in a place of its own for each kind of removal.
  The agent's unsubscribe and the end of a task subagent's follow are owed in the session's records, as `unfollowed`, and each resume asks for them again, also where the row no longer has the topic.
  An answer that comes after the session was left cannot be saved, so only that second question ends such a debt.
  A person's unsubscribe is owed in its own `removal` record, and the session asks for it again and again while it runs.
  A role's topics that end with the role are owed nowhere, since they are never among the saved follows and so the next resume takes them out.
  A notice topic can be the role's and the agent's own at once: the agent's follow is saved and stays when the role ends, and an unsubscribe ends only the agent's part while the role is held.
  Those of an earlier session are owed nowhere either: its records are closed, and its own next resume takes them out.
  What a resume itself could not take out, the next one does.
  A call that a killed process sent can reach the listener late and put a topic back that this process took out.
  So the answer to a registration names the row, and a topic that this process removed is taken out once more where such a call was possible (`expectLateCall` in `packages/envoy-client/src/host/removals.ts`).
  The first registration at least 20 seconds after the unanswered try or the start does so (`returned` there), and only for the session that the call was for.
  That happens once for each such call, since a second open process of the session can follow the topic.

- A resume trusts the follows that the session has saved once their list has the mark `rowTaken` (`packages/envoy-client/ARCHITECTURE.md`).
  It follows those, and in one unsubscribe it takes every other topic out of the listener's row, together with the unfollows that are still owed.
  Private addresses and role lanes stay, since no saved follow names them.
  The saved list leaves out a topic that Legion's plugin follows only for a role (`subscribeLegionNotice`), so a resume takes it out as well, and it returns with the claim of its role, when the plugin follows it again.
  A notice that was stored on it before then is not shown.
  Where the list has no mark, as an older plugin saved it, or no follow was ever saved, the session also follows what its row holds, so that no follow is lost.
  Where `envoy-agent` brought the session's messages before this start, the saved list is made new first, from the row and from what the agent asked of that program (`ENVOY_ASKED_FILE`, same document).
  What the agent followed there by itself is then no longer in `envoy-borrowed-follows`.
  A session that never saved a follow therefore keeps a closed role's topic whose removal got no answer, and gets that topic's messages.
  Until the listener has answered that read, each pass asks again, and a message on a topic that the session neither follows nor has left goes back to the stream, since the row may name its topic.
  A listener that has no row for the session has answered too.
  A topic that was left while the read ran does not come back with its answer, and is taken out of the row again.
  The file of a session that was opened and left can still be empty, so a return to it reads the row as well; the first start of such a session does not.

- Before `envoy_role_set` asks the listener for a role, the plugin saves a note of the role, the time and the role that the session leaves for it in the session file (`envoy-role-asked`, `src/asked-role.ts`), and it does not ask while Oh My Pi has not saved the note.
  Any answer settles the note with an entry that asks for no role, and a granted role does so only after its topics are registered; a Stop does not settle it, and neither does a move to another session, whose file is not the note's.
  A claim or a pass that ends after such a move changes neither the note nor the followed topics of the session that is open then.
  A claim that ends after a later request settles only its own note: it adds the roles that it still has to hand back to the later note, and the end of the later claim keeps them.
  After a kill, the next process of the session first claims the noted role softly, with the note's session as the previous one.
  Once the session has it, the pass hands back the role that the note leaves and tells the agent; a refusal that names the session itself means that the killed process got the role, so it counts as having it.
  If another session holds the noted role, the pass tells the agent so and restores the role that the session was to leave.
  While the listener does not answer, the pass restores the role that the file records and hands nothing back, and each later pass asks again.
  A noted role that the launch names for this session (`ENVOY_SESSION_ROLE`) is claimed after that restore, since the launch claims it by its own rule.
  One that the launch names for another session is not claimed: the pass tells the agent so and restores the older role, and a later pass hands the noted one back if the killed process got it.
  Until then it follows the noted role's topics from the noted time, from before the first message can come and beside those of the restored role: a post that the killed process was owed would otherwise be confirmed without showing.
  If Oh My Pi cannot give the branch at that moment, the last note in the whole session file counts until the branch can be read, so the relay does not wait for it.
  A refusal ends these topics as the end of a role does, and a grant makes them the role's with the noted time.
  A process that holds a role by any other way than that restore leaves a note it did not write alone, since the writer may still run.
  A claim of the Legion plugin writes and ends the same note where the session has a role to leave or an open note.
  It writes none otherwise, since no role can be left over and the Legion plugin claims again at each start.

- A role that a move leaves is handed back only once the session has the new one, and in the name of the process that held it when it made the move.
  Where another process may hold it, as with two terminals on one session, the pass first claims it softly and hands it back once that is granted: the listener grants it only when no process has renewed the claim in its live window.
  The settled note names each role that is still to be handed back, so each later pass and the next process of the session try again.

- A role whose claim got no answer is handed back too, since the listener may have granted it, or may still get the claim (`roleClaimMayLand`).
  A claim that the deadline of its move cut off counts as one without an answer.
  The settled note names it with this process and a time, `until`, and each pass hands it back until that time, whatever the listener answered before.
  It leaves the note earlier only where the session gets the role by another claim.
  A start does not take such a role from the session's registry row for the role that the session has.

- A role that Legion gave stays: once Legion's plugin has claimed a role in this process, `envoy_role_set` refuses another one in that session and in its forks, and sends nothing.
  A role that the launch names is not Legion's, so the agent can move off it.
  A process in which Legion's plugin has not made its claim yet refuses nothing, since the session file does not say who gave a role.

- A session is told once for each time that the listener withholds its GitHub topics, and is not told when they come again.
  Every other outage of its messages goes to the log alone.
  A move to a session that is no fork of it starts this anew, so the session that is opened is told of the interruption that it is in.
  A fork already has that notice in its conversation and is not told again.

- The session receives only from its durable consumer's relay subject, and answers `done` only once the session's store holds the message's line and its append-only host record (`envoy-host-record`).
  The parent session receives a message only through its own relay.
  Through the same relay a task subagent receives the topics that it follows and the messages to its private address, which go to the parent where the subagent cannot take them.
  For a message to a private address, the parent saves a `hand-over` in its own records before the subagent gets it, and a completion once the subagent has saved it and its model has produced output after it, so the parent can say after a restart that it may be a repeat.
  For a post on a topic that only subagents follow, it saves neither, only the relay position: the post is answered once each of these subagents has saved it, ended or failed to take it.
  A copy that comes while a subagent still saves the post goes back, also where the main agent follows the topic; each reader that already has the post takes no second copy.
  A subagent that ends before its store confirms the line gives the post up: it is answered `done`, and the log says so.
  If the relay closes while a parent card is prepared or waits for the store, the frame goes back at once, and a later relay of that session shows the card or finds its line.

- A card that Oh My Pi has lost unwritten is handed over again at a heartbeat (`handBackWithdrawn` in `src/unwritten-frames.ts`), and one that it drops at a change of session goes back with that session.
  An idle Oh My Pi can still have the card: after a run ends it holds a waiting card for a second before it starts the card's turn, and `isIdle()` does not tell of it.
  `hasPendingMessages()` tells of it from `v19.9.0-sami.20270101-113110` on, so the heartbeat leaves the card there; an older Oh My Pi says that nothing waits.
  So each card goes out under a tag (`hostTag`), and the heartbeat asks for that tag with `withdrawQueued()` before it hands the card again or gives it up.
  A card that Oh My Pi gives back is handed again, and one that a run has taken stays there.
  One that Oh My Pi no longer has is handed again where the session has no line of it: a `/clear`, for example, drops a waiting card.
  Where the session has that line, the heartbeat settles the card as written, since Oh My Pi can save a line without an event for it.
  A message and its corrected version have one tag, so a heartbeat asks for a tag once, and the line must be that of the same version.
  The heartbeat asks for a person's typed message too, by the message's id, before it gives the message up for a new delivery.
  A skill that Oh My Pi gives back is typed again at once, under the same claim and the same record that it has started, so it runs once and its person gets no message about it.
  The heartbeat does not ask for any other typed command that has started: a second typing could run the command's own code twice, and only the copy that Oh My Pi still has can run.
  An Oh My Pi without `withdrawsQueuedCards` drops the tag of a card and is asked for no typed message: it starts a waiting card's turn as soon as the run has ended, and a card that still waits once it is idle is handed again.
  A card is registered as waiting for its write before Oh My Pi gets it, since the host can report it written before the call returns.
  The plugin takes the next frame as soon as it has handed this one to the records, which keep the frames in order: a frame that waits for the records would otherwise hold the later ones back, where no Stop reaches them.
  A command can end while the session stops, after its relay closed and before its journal does, so its frame then saves the outcome by itself.
  The notice of a message that the session could not be shown is a card with that message's identity, and the message counts as handled only once the card's line is saved, since a kill before that would lose the message and the word of its loss.
  Oh My Pi's `pendingWork()` names the next deadline among the timers an extension makes with `ctx.setInterval` and `ctx.setTimeout`, and counts no plain timer (`src/session-timers.ts`).
  So work that only keeps a registration or a view fresh runs on plain timers, each of which catches and logs its own error: the registry heartbeat, the plan reread and the context frame's trailing publish.
  Work the session owes runs on the host's timers, so a session that owes it shows a wakeup: the hand-back of an unwritten card, notice or turn, and of a Stop's notice that Dispatch did not take (`src/unwritten-frames.ts`); the retry of a Stop that its person has not heard of, which the heartbeat also looks for on the native path and after a Stop on the relay that met a message of the native one, since such an end can be saved after the Stop; the start's registration retry until a registration is accepted; and the heartbeat itself while a saved task report can be replayed, since its registration recovers the role whose regain replays the report.
  Each of these stops once nothing is owed, and at shutdown.

- Beside Envoy's own program (`ENVOY_INBOUND=off`) the plugin receives nothing and registers nothing, because that program registers the session and delivers its messages.
  It opens no connection for messages, on the relay or on the native path, asks for no path, and has no live view.
  The program also claims the role that Legion gave the agent, keeps it and gives it back, so the plugin only remembers its name: a claim of the plugin has another client instance, and each of the two would take the role from the other.
  The steps of a registration and of a role run as they do elsewhere, but `registryBeside` (`src/program-beside.ts`) stands in the place of the listener's client: it answers that the session is registered and has the role, and sends nothing.
  Only the end of a topic that Legion follows for a role goes on from there to the program.
  The main conversation's topics, role and inbox, and the notices that Legion follows for the role, are asked of the program at `ENVOY_AGENT_SOCKET`: the program would register again a topic that ended at the listener alone.
  A tool tries for 10 seconds where the program does not answer, and then says so; where the variable is not set, it says that.
  No pass and no start of a session waits for the program.
  A task subagent follows no topics and takes no role there, because both belong to the main conversation, and its inbox stays empty.
  The topics that `ENVOY_ROLE_TOPICS` names are not followed, because the program does not know that variable.
  Receiving that is off for a fault still refuses the claim and the subscriptions, and the start tells of that fault alone.

- Oh My Pi lists a line, and gives it to the model, before its store holds it, so the plugin asks for the save itself, with `flushSyncThenConfirm()` of Oh My Pi's session manager.
  Oh My Pi's published types leave that function out, so an update can drop it without a word: a test on the pinned build guards it, and where it is missing each line counts as saved once it is written, which the plugin logs at its start.
  The function speaks of the session that Oh My Pi has open, which a person can delete or leave during the wait, and it says yes for a line that Oh My Pi dropped because it was closing the session.
  So a yes counts only while the session is the same and its list still holds the line.
  A session without a file yet gets a yes at once, so the store of each session calls `ensureOnDisk()` first.
  A session file takes a line without a sync of the disk, so a loss of power can still take the line, as on Claude Code and Codex.
  The function also rejects for a moment, such as at a late check of the session's lease, so neither a rejection nor the plugin's own time limit is an answer: the frame stays open with `progress`, and the plugin asks again for the same line and writes no second one.
  Oh My Pi waits for the plugin's event handlers, so no handler waits for a save without a limit.

- Before Oh My Pi gets a card, the plugin saves a note that it hands the card over (`hand-over`); for a person's message the saved accept is that note.
  A start that finds the note and no line cannot tell whether the agent acted on the message, so the message shows again with the line that it may be a repeat (`MAY_BE_A_REPEAT`), also where it had only waited in Oh My Pi's queue or for its picture.
  A prior hand-over without a line stays a possible repeat even if Dispatch did not accept a user turn.
  A typed message whose line was not saved leaves only its saved attempt, which the plugin writes before it asks Dispatch for the message.
  So before a Retry of it is taken, the plugin asks Dispatch, and the Retry is a possible repeat where Dispatch had given that attempt to the session or does not answer.
  An accepted Retry carries that warning in its typed words too, without changing a shell or slash command.
  A Retry in another mode is the same possible repeat, whether it is typed or comes as a card, and a Stop treats it so too.
  An older plugin reads past the note, which no record needs to be understood.
  An Oh My Pi without `sendUserInput` gives a person's message no tag, and its line cannot be told from the same words of someone else, so the plugin answers that message when the running process finds its turn by the text, and saves no line for it.
  So a message that such a session took and had not answered when it ended can show again after a restart, as a card.

- While the store does not answer, no new message is shown, and the plugin tells the agent of a message that waits for the records and of a start that cannot open them.
  A failed start closes its records at once, so the minute until that notice belongs to the session: only an answer of the store or leaving the session ends it.
  That notice waits for an idle host as every notice does, since a running turn would run one more model turn for it.
  A notice with a lasting id, such as that of an answer that Dispatch did not confirm, is saved before the host gets it and counts as shown only once its line is written: Oh My Pi writes the line later, and drops it from its queue when the session is left.
  Oh My Pi gives a journal no id, so the records name the session in that place.
  Dispatch is told how many of the person's messages wait for the records, once one has waited 10 seconds, and again when that number changes (`packages/envoy-client/src/host/held-messages.ts`).
  A message counts while its save waits (`heldByRecords`), while the coordinator's questions to the records wait for it (`waitsForRecords`), and while it waits in the coordinator's lane behind a message that waits for the records.
  Only the live agent view reads that number, so no delivery waits for the report, and a refusal or a silence of Dispatch changes no delivery.

- Startup imports completed legacy entries, follows, command receipts and Stop withdrawals on upgrade and after rollbacks, and keeps all handled identities for the conversation's lifetime without count eviction.
  The plugin marks its own command receipts with `host_records`, since takeover would otherwise take them for an older plugin's.
  An older plugin notes an attempt before Dispatch gives it, and its line names the message alone, so a line, a card or a take counts for the oldest attempt that has no end yet, and a Stop for each of them, with all words written before it (`legacyAttempts`).
  A Retry that was only noted then shows, or its sender is told why it does not.
  An imported row keeps the time it was written, since a Retry counts its 72 hours from when the message was shown.
  An older entry names a person's words by id alone, and takeover imports the id as a message.
  That covers a comment too, since a repeat of a person's words is found by id, recipient and attempt, not by their kind.
  Each imported record gets a new id, since a later takeover can compute the same content again and the records refuse a used id on another record.
  The follow times are saved with a relay position only when they changed, so a position without them leaves the times saved before it as they are.
  A fork inherits the newest follows, the names that the agent asked for and the unfollows in the copied journal, whether a replay-state entry or host records hold them.
  It inherits no relay position, handled-message records or native consumer identity from the original session.
  A later release's entries that name the fork still belong to it; the copied prefix does not erase them.
  An older plugin's note of an attempt names no session, so it counts as the parent's where it is older than the fork or a later entry of the older plugin names another session, and otherwise as the fork's own.
  A card in the copied conversation counts as shown in the fork, whichever session wrote it.
  Takeover writes its completions in parts of at most 200 records, and writes the follows, relay position, attempts, commands and initialization last, in one part.
  Only that last part holds an initialization, so a session whose process ended between parts still needs its takeover at the next start, and a fork still takes its follows from the copied journal.
  The next takeover counts the completions written since the last initialization as its own: it leaves them out when it decides what was handled, and skips a card only where its whole set of names was written, so it ends where one takeover that was not stopped ends.
  A walk of the journal yields between slices, one walk runs at a time, a survey copies what it returns before the next walk starts, and a move of the branch during a walk makes the next read list the journal again.
  A walk reads the host's live list of entries (`getEntriesView`, or a copy from `getEntries` on a host without it) and, before it yields, copies only the entries past those it walked before, so a read after a card costs what the journal gained.
  Oh My Pi 19.9 grows that list in place and puts a new list there for any other change, so a walk keeps what it walked while the list is the same one, no shorter, with the same last walked entry; a new list or a copy must hold each walked entry at its place, or the walk starts again.
  A read whose leaf has not moved skips the walk only while the live list is that same list with the same length and last entry; a host without the view gives only whole copies, so there it trusts the leaf, and a confirmation or a save finds its entry only in a walk that lists the journal again.
  A returned command whose refusal is already in flight shares that answer without waiting for its old acceptance continuation, so later messages can reach the resumed session while the refusal and earlier save are held.

- A person's message stays where a Stop finds it from its arrival until Oh My Pi queues it, or until the start of a shell command is saved, whatever it waits for: the records, a read of Dispatch, the accept, or another message's picture.
  It is in `heldInputs` before Dispatch is asked and in `pendingInputs` from then on, with no gap between them, and each step after a wait checks again that no Stop took it back.
  A Stop during a read of an earlier process's attempt treats its outcome as unknown until Dispatch says what was accepted.
  That uncertainty affects the Stop only, so a never-accepted attempt can still be taken anew.
  A Stop that cancels the read releases the delivery lane while its reply waits, so later mail can show.
  A Stop takes back no card that Oh My Pi has queued under a random tag or under none, so the agent still reads that card after a Stop.
  The turn that such a card then starts is a new one with an id of its own, and a second Stop ends it.
  The promise of Oh My Pi's `abort()` resolves once the run has ended, and that settles the stopped turn (`interruptAgentStreamTurn` in `extensions/envoy.ts`).
  The next run can start before that, and some modes of Oh My Pi give no promise, so the next `agent_start` settles a stopped turn too.
  An `agent_end` that continues settles nothing, except where the run waits for background work (`awaitingAsyncWork`), since Oh My Pi can report the end of the stopped run before the Stop, as the next run starts, or after that.
  A Stop is answered once its turn is settled and its withdrawals are saved.
  An abort that throws or whose promise is rejected has failed: a later Stop is told so, and a run that goes on keeps its id.
  A Stop tells the person of each message that waits as such a card that the outcome is not known (`cardsStopped` in `src/unwritten-frames.ts`), once for each card, and its record then says `stop-not-known`.
  It leaves out a card that the conversation already holds.
  Where Dispatch is still asked for the message, its answer decides: an accepted message is taken back then, and the Stop's answer waits for it.
  That Stop is saved on the attempt at the press, so a kill before Dispatch's answer leaves the message taken back.

- A person's card goes to Oh My Pi under the message with its attempt (`handledAttemptKey`) as its tag, so a Stop takes that card out of Oh My Pi's queue and leaves a comment, another agent's card and a notice there.
  A card that no Stop and no take-back names goes out under a random tag (`newCardTag` in `src/host-records.ts`), which only the heartbeat asks for.
  An Oh My Pi that keeps no tag on a card drops it without an error, so the plugin asks `withdrawsQueuedCards` on the session's context, and never a version number.
  Without that member a card goes out untagged and stays in Oh My Pi's queue, its person is told nothing of a card that Oh My Pi wrote and no request carried, and an earlier attempt that the Stop withdrew is told at the next start.
  A card that a run had taken and not written ends as a typed turn in that state does: its Stop is saved, and the Stop's answer does not name it.
  The stopped run still writes such a card before it ends, so the card counts as shown and the agent reads it in the next turn.
  Where the run ends without writing it, its person is told that the outcome is not known.
  A person's card that Oh My Pi wrote while it was idle is in the conversation before a model request carries it, so a Stop before that request tells its person that the outcome is not known, and the record stays `conversation`.
  `before_provider_request` says that a request carries it, and so does the model's answer, because the `devin-agent` transport sends no such event.
  A card written during a run is not counted, because its line is written where the run makes its next request.

- A Stop names a message as withdrawn only once the records hold the withdrawal of its newest attempt made up to the press, the one that Dispatch marks as not run, and no copy of that attempt has shown or still waits, since the person would otherwise read "not run" of words that the agent has.
  Dispatch marks only that attempt, so once the withdrawals are saved and the Stop is answered, the plugin tells the person of each earlier attempt that it took back that the stop withdrew it.
  Where Dispatch does not take those words, the next start sends the same ones, once, and saves nothing more.
  The same possible-repeat fact that adds the warning to a recovered card or typed Retry makes its Stop outcome `stop-not-known`.
  It stays unknown even where this process takes back its waiting copy before Pi gets it.
  A possible-repeat typed turn leaves the unwritten-turn list before its bounded Stop save, so idle heartbeats cannot answer it first.
  The held-input path uses the same save-before-answer order.
  A Stop answer remains pending until its completion record saves; a failed completion save retries through the same Stop notice path instead of losing the frame.
  Every copy of an attempt that a Stop took back shares one report to Dispatch (`#reportStop` in `src/unwritten-frames.ts`): a refused report is sent again once for all of them, and one that Dispatch took is not sent again, also where the save after it failed.
  The report's key comes from the attempt and its text (`stopNoticePoster` in `extensions/envoy.ts`), so Dispatch stores it once where its answer was lost or another process sends it again.
  After a refusal the next try has a new key, since Dispatch keeps a refusal under the key that it refused.
  The answer waits at most `STOP_SAVE_WAIT_MS` for those records and for the report to Dispatch, both together, and the person of each message that it leaves out is told that the outcome is not known, which the record then says too (`stop-not-known`).
  Where Dispatch gives no answer to that question, or refuses the session's sign-in, the message goes back, and the log gets one line for each session and cause (`returnsLog` in pi-shared's `src/stop-told.ts`).
  Where Dispatch refuses to say what a Stop told the person, nobody knows it, so the message neither runs nor shows and counts as a failed delivery, and after the last try the agent gets the notice of a message that was not shown.
  On a host without `withdrawQueued` a Stop takes no message back: it aborts the turn, and keeps a shell command from its start while that start is still being saved.
  Oh My Pi's queue knows a typed message and not its attempts, so an attempt that a Stop withdrew leaves the turns that are found by message, and waits on its own until its person is told.
  Only the row of a turn that Oh My Pi was given and no longer queues can show what became of it at a Stop, so the person is told that its outcome is not known only where the journal holds no such row.
  That Stop is saved on the attempt before its person is told and before it is answered, since the session can be left before the row could come, and the message would then show on its return.
  Only a save that takes longer than `STOP_SAVE_WAIT_MS` ends later: the person is told and the Stop is answered before it.
  An idle heartbeat neither tells nor releases such a turn while its Stop is still being saved, and the save has the same limit as every other save of a Stop.
  It names at most `AGENT_STREAM_LIMITS.withdrawnMessages` messages, since Dispatch refuses the whole answer where the list is longer.
  Each one past that number is saved as withdrawn too, so it does not run, and its person is told that the stop withdrew it.
  Where Dispatch does not take those words, the next start tells its person that the outcome is not known, as after a Stop whose answer was lost, because the records do not say what the answer named.

- A person's command goes through the shared records like every other message: it is saved as started before it runs, and one whose session leaves before that save is answered as not run.
  Whether it may run is decided at that save (`begin` in the shared delivery) and not when it came, since a copy can start, or a Stop can come, while it waits.
  A command that the session could not start within a minute of its accept does not run, since its person no longer expects it.
  Only the time that the process was gone since the accept's record and the time that the records were silent count, so a command behind a long turn or a picture still runs.
  Silence starts when the unanswered store question was issued, not when a refusal or timeout arrives.
  A started command that comes back never runs again: Dispatch is asked first whether its person has an answer, and is told that the result is not known only where there is none.
  A late command that Dispatch never accepted is a card, not a command refusal; an acceptance-attempt alone does not prove a take.
  Where no hand-over is saved, an unaccepted attempt is asked again before choosing a turn or a card.
  A command that was sent before an upgraded session began its records never runs either, since it may have run already.
  Between that save and the start, the plugin also writes `envoy-dispatch-command-receipt`, the one entry by which a release without these records sees that the command was started, so a return to it neither runs the command nor shows it as a card.
  This build decides nothing by its own mark.

- A Stop's notice that Dispatch did not take and did not refuse for good stays owed, and is sent again at a later heartbeat.
  The answer to a side question, a refusal of a message, a command's outcome and the reply to a message whose session closed before the agent saw it are sent again by `sendDispatchAnswer` (`packages/envoy-client/ARCHITECTURE.md`) for as long as the process runs.
  Such an answer belongs to its session, not to the time that the session is open: it is still sent while the process has another session open, and the message, which comes back once its own session is open again, joins that answer and is neither asked nor run again.
  Where Dispatch refuses it for good meanwhile, the notice waits for its session, and the message is recorded only after the notice.

- A role's topics stay registered after the role ends, with the end saved: a post stored before the end still shows, and a later one is confirmed without showing.
  The plugin takes none of them out of the listener's row, since it cannot know that nothing is owed any more (`packages/envoy-client/ARCHITECTURE.md`).
  The end is saved after the claim that causes it, so a process can die between the two: a start therefore ends, at the time of the last claim, each role topic that the saved position still follows and that no role holds, or the first registration would drop the topic with the posts it was owed.
  A topic that is followed since later than that claim belongs to a claim that was not saved, so it ends at the start.
  A topic that the agent or a person ended is none of these, although a role names it.
  So the position drops it once the listener has confirmed the unfollow (`releasedFollows`), and a start leaves out each topic that the saved list owed then.
  A follow that a move cut off is owed in the same way.

- A registration names a role's topic for the first time only once the topic's start time is saved, whether the agent, the launch or the Legion plugin asked for the role.
  After a kill between the two, the listener would send posts of a topic that no saved position names, and the next start would take the topic as new and confirm them without showing.
  The wait ends at `FOLLOW_SAVE_WAIT_MS`, since every registration of the session waits behind it and a silent store must not leave the session unregistered.

- The records are entries of the session's own Oh My Pi journal (`src/host-records.ts`), whose behaviour sets how they are read and saved.
  A copied journal, such as a fork's, also holds the records of the session it was copied from, and the projection passes over those.
  A save that failed may have left its entry in the journal, so the next try asks for that entry and adds no second one.
  Oh My Pi's store takes the entries in their order, so the save of a line's record covers the line too.
  Oh My Pi says that all is saved for the session that it has open at that moment, and a session that it closed drops an entry without an error, so its word counts only while the same session is open and its journal still lists the entry.
  A typed turn's tag names the message and not the attempt, and an attempt is saved before Dispatch is asked for it, so a refused Retry can stand between a message and its line.
  Dispatch gives a session one attempt of a message, and the line belongs to that one: the plugin knows it from the answer to its accept, and after a restart from how the other attempts ended.
  Where two attempts are left, the line belongs to neither until a returning copy of one has asked Dispatch, and to both where Dispatch will never say, so the words show once in each case.
  Oh My Pi reports a message a moment before it lists the message's entry, so the records look for that line again a moment later.
  Oh My Pi copies the whole list of entries for each call, so the records ask for it only once the journal's leaf has moved, and they find a card by the keys in its `details`, which loads no old card's text.
  Oh My Pi parses an older message's whole stored record to give its tag, so only a search for a message reads the tags.

- These steps are claude-envoy's too, so a fix lands in both: inbound renders only through `renderInbound`, a person's Send or Aside becomes the user's turn only through `acceptUserTurn`, and role records go through `roleHeldBy` and `mayActOnRoleRecord`.
  What a Stop told a person is read only through pi-shared's `src/stop-told.ts`, in claude-envoy too.

- A card reaches the session as an aside that triggers a turn, never as a steer:
  a steer joins the queue a person's typed message waits in, which releases one per step, so cards would pile up ahead of the person.
  The exceptions are a startup-phase card (`src/card-wake.ts`) and an inert card, a steer handed only to a settled host (`src/unwritten-frames.ts`).

- A card's text reaches Oh My Pi in a bounded size (`src/card-room.ts`).
  A person's message never waits and is never cut, at any size.
  A Dispatch card is a person's when its actor, or the actor of the event behind a Dispatch notice, is a user or cannot be read; a Dispatch event or notice that an agent caused is an event card.
  An agent's message never waits: up to 65,536 bytes it arrives whole, and above that it arrives at once as a stub with the sender, the event's ID, its first lines, its size, a note that it is not the whole message, and the file that holds it whole.
  The stub is a record of at most 2,048 bytes; it gives the event's ID, topic and file their room before the sender and the first lines.
  The file is under the temporary directory's `envoy-cards-<uid>`, one directory for each Unix user.
  The plugin removes event cards' files before an agent's message's file, so that file outlives the card:
  it keeps every file for a day, then trims event files toward 512 files and 64 MiB a session, and removes a message's file once it is seven days old.
  A session holds at most 2,048 files or 256 MiB.
  To save an agent's message, the plugin removes the oldest event files of any age until the message fits, and removes none when that would not make room;
  past that, and for an event card when only young files are left, the stub says that the store is full, and names the event.
  The limit is kept per process: two processes that save into one session at the same moment can pass it by a few files.

- The card text that Oh My Pi has been handed and has not written is bounded.
  Oh My Pi queues the asides that it gets during a run or a compaction and adds all of them to its next request,
  so the plugin limits the card text that it has handed and Oh My Pi has not written:
  `src/unwritten-frames.ts` for the session, and `src/subagent-inbox.ts` for each task subagent.
  An event card, from GitHub, a program or a Dispatch event that an agent caused, goes whole while that total stays within 65,536 bytes, as a stub while it stays within 131,072 bytes, and otherwise waits in the plugin, in order, until Oh My Pi writes the cards before it.
  A card no larger than a stub goes whole where the total asks for a stub.
  A later event card waits until Oh My Pi accepts the send of the one before it, so a refused send keeps the transcript in order;
  a send that Oh My Pi has not accepted after two heartbeats holds the cards after it no longer, and its bytes stay in the total until it settles.
  A card whose relay has closed is given back at once and holds nothing, but its bytes stay in the total until Oh My Pi settles its send.
  An inert event card counts toward its own total, of the text handed since Oh My Pi last built a model request, since Oh My Pi writes it at once and adds it to the next request; past the same limits it is cut or waits for the next request.
  A card that waits only for that request does not make `turn_running` true.
  A person's message and an agent's message count toward the total.
  A notice keeps its own rule, a settled host, and the total leaves it out, but a notice of more than 65,536 bytes also goes as a stub.
  The total counts text only; a picture goes as it is.
  A stub keeps the identity and the tag of its card, so the records take its line as the card's line.
  A card that waits, and a stub, gets its `done` only once Oh My Pi has written its line, as every card does.
  A task subagent that ends while event cards wait for room gives them up, as it gives up the cards that it has not saved.

- A `/clear` (`session_clear`) gives back the cards that Oh My Pi dropped.
  Oh My Pi has dropped the cards that it accepted and had not written.
  On a host that tags cards, the heartbeat's withdrawal check finds each dropped card gone and gives it back, so the clear itself gives back nothing.
  In a task subagent and on a host without tags, the plugin gives back each card that has no line and no running save and was handed while the journal's newest `reset_boundary` entry was not the clear's, so Envoy delivers it again, and a card handed after that entry stays;
  a card accepted in the moment between Oh My Pi's queue reset and that entry can come twice, as can a card whose send Oh My Pi takes into its new queue only after the clear, and nothing is lost.
  When such a card is inert, the inert total counts one card fewer than Oh My Pi holds until the next request, since the plugin cannot tell that Oh My Pi kept the first send.
  On a host without tags, a card handed before that entry whose send Oh My Pi accepts only after the clear is given back once Oh My Pi accepts it, if it has no line then, and a card whose relay has closed frees its room then.
  An inert card that a clear finds with no line takes its bytes out of the inert total at once, since Oh My Pi dropped it and will not add it to the next request.
  A card given back at a clear starts no turn while admission is closed, and it waits in its place, before the cards that came after it.

- A start, and a `/resume` of another conversation, wakes the agent once for all the messages that it has not read (`CardWake.resumed`).
  A message counts as handled from the moment that its line is saved, and Oh My Pi writes the cards that still wait as it stops, so nothing else would bring them to the agent.
  Read means that the model has produced something after the line.
  An answer that ended in an error does not count, nor does one that the program's stop cut off.
  Oh My Pi shows such a stop by its entry `session_exit` before the answer, or by a fixed error text, which the next start also writes after a kill.
  A turn that a person ended does count.
  A `/clear` takes the lines before it out of the agent's view, so they bring no wake.
  The check comes one second after the start's handlers, since Oh My Pi gives the start's own prompt after them, and that turn goes first.
  Only the prompt of Legion's controller holds the wake back for longer, so in another session whose start takes more than that second, the wake can come before the prompt.
  A run with a prompt of its own (`omp -p`) gets no wake, and a card that comes before the prompt starts no turn: Oh My Pi refuses a prompt during a turn, and here the wake's turn would run before the prompt.
  Its prompt's turn reads those messages, and the next start wakes the agent for the ones that it did not.
  Oh My Pi writes no `session_exit` before a conversation's first answer, so a plain quit in that first turn brings no wake.

- A `task` subagent's private address is an exact subject on its parent's consumer, so broker-bound pods do not need a new token or connection.
  The plugin advertises it only after the listener confirms support and accepts the subject.
  The host's roster or transcript ancestry identifies the owning relay.
  Worker-thread subagents use the main thread's relay through a process-local channel.
  The parent can revive a parked child to deliver a reply.
  A child attaches before its revival has ended, and a message written by then starts a turn that the revival waits for, after which Oh My Pi closes the child because it no longer runs.
  So the parent writes a direct message only once the revival has ended.
  A revived child's dedupe starts empty, so the parent writes each direct message a child took into its own host records: the parent drops a copy that they hold before any revive, and a restart does not tell it to the parent.
  Oh My Pi reports each entry of a burst to the child one after another, so a child can close, or be handed a message again, before it has confirmed what it took.
  It then looks in its own session: a message its model has answered was taken, and one that stands there unanswered was not, because Oh My Pi also writes the messages a closing session still queues.
  So a message to a private address is handled only once its line is saved and the child's model has produced output after it, while a topic post is handled at its save.
  Output that was aborted or ended in an error does not count, nor does output that ended before the line came, such as the call of a long tool.
  Until then the parent hands the child no copy, and a child that gets one after its parent changed session refuses it.
  A child's written event or answer is not a durable save: its own session manager must confirm the listed line before the parent completes the message.
  A refused or timed-out child save is retried without submitting the line again.
  Identity, the repeat line and the session's store hold live together in `src/subagent-inbox.ts`, and the worker protocol carries the identity unchanged.
  A saved line without an answer is replayed with `MAY_BE_A_REPEAT` and starts a turn; a saved answer is matched by identity, never stream position.
  A line that an older release wrote names its message only in its card, so the event id, the sender and the words are read from there.
  A child gets a message to its private address at most twice, and the lines in its conversation count the copies, because they outlast a restart.
  After the second stop without an answer the message goes to the parent.
  All messages for that subagent share one hold, which tells that conversation after a minute without a store answer and once again when the store answers.
  Neither notice starts a turn: an aside does so in an idle Oh My Pi even with `triggerTurn: false`, so an idle subagent gets a steer, and a working one an aside, because a steer cuts its tools short.
  When the child ends, one final save is attempted; an unconfirmed line remains mail for the parent, marked as a possible repeat.
  The parent also routes ordinary topics to the main-thread conversations that follow them, and still takes the posts that a role's ended topic is owed.
  Subagent interests are not restored as the parent's on resume, except private addresses, which are held until their subagent comes back or their waiting mail is told.

- The topics of a running subagent stay with the session that started it, over each move of the process (`subagentTargets` in `extensions/envoy.ts`).
  They count while that session or a fork of it is open.
  A new session registers none of them.
  On the relay path, the subagent is shown each post from the time away, once, after the return.
  The subagent can follow a new topic while its parent's session or a fork of it is open; in any other session the call is refused.
  An unsubscribe, a person's removal or a refusal of the same topic in a session where they do not count leaves the subagent's follow alone.
  Where a subagent ends while they do not count, or a fork that registered its topics is left, a topic comes off that session's row only once that session is open again.

- While the parent's registration holds a private address, an agent's message for it ends in the subagent's conversation or in its parent's, never in a silent `done` (`src/ended-subagent-mail.ts`).
  Only a subagent that cannot be woken, or that ended, loses its address: one that is attached and slow to answer keeps it, because the model of a worker thread answers later than the parent waits for the worker's reply, so the end of that wait is neither a stop nor a failure.
  The error of that wait carries the worker's later reply, because a stop that the worker reports then counts too.
  From the moment such a later answer comes, no stop counts for that message, although the message counts as handled only once the parent has saved it.
  Until then the message is still at the worker, also where the subagent comes back before that save, and the end of the subagent waits for the save, so nobody gets a message again that was answered.
  A refusal names its reason in the field `childRefusal`, since a subagent that Oh My Pi wakes in another folder loads the plugin again and has other error classes than its parent.
  A link that closes while a message is still unanswered at the worker is such a stop too, because the parent cannot tell whether the child had shown it.
  A subagent that stopped twice without an answer to one message keeps its address too, and only that message goes to the parent.
  A subagent that is attached again takes its address back at once, with the mail its parent has not been told; only a card already handed to the parent stays the parent's.
  That includes a message that an earlier worker thread held, because a thread that died sends no reply.
  Its return counts as the stop that the dead thread could not report, so the message comes back as a possible repeat also where its line was lost.
  A subagent can end while the parent still waits for its word on a message, and the parent's notice then says that the message may be a repeat.
  The parent's notice carries the full identity of every message it covers, so a restart finds each saved line before making a new group.
  A notice handed over without a confirmed line can show again with the possible-repeat warning.
  The warning is a line beginning `This may be a repeat` on a card or typed Retry, and a `repeat:` field with those words in an ended-subagent notice.
  The address is released only after a quiet time, within one unbroken connection, that is longer than the listener's longest wait before it sends a refused message again, because an edge listener has few messages out at once and a release drops those still behind them.

- A Legion controller is told every event delivered to its conversation, on the native path from the moment that the program is one (`showsEveryEvent`); a person's Dispatch post to it is first checked against Dispatch's stored copy.
  Private record frames use the shared client's validated canonical interest matching for both the parent conversation and task subagents.

- Every path that runs per model request, per watch, per history page or per message to a subagent follows pi-shared's read-once rule (`packages/pi-shared/ARCHITECTURE.md`): a typed turn's tag and a card's details are read once per process, and the projection of a card names the entry it wraps (`STORED_SOURCE`), so its readers share that read.
  A model request's card ages and failed replies, and a history page's handled deliveries and history start, are walked only over the entries the session gained since the last walk (pi-shared's grown fold).
  Before a main-loop request reads its branch, the walks of its cards' ages and of its tools' start times are advanced over what the branch gained in slices that yield the event loop, one request after another so each still decides in the order it came (`readCardTimesAhead`, `readToolStartsAhead`): the first request after a resume would otherwise read every entry of a long session in one block.
  A request whose host moved to another session while it waited on that walk writes nothing into the session the host moved to.
  A message to a subagent looks for its copies among every line of the subagent's conversation, so each line's identity, and the identity that an older release's card prints without details, is read once per process, from one read of the line's details and its text (`cardIdentity`, `src/subagent-inbox.ts`).
  Before a message decides, the lines it has not read are read in slices that yield the event loop, one conversation after another for all subagents of the process, because a message to nine subagents would otherwise start nine walks whose slices run back to back; a message still decides after the one that came to its subagent before it, and a read stops when its message stops.
  An event card keeps its order only behind earlier event cards and may wait for room, so it lets later messages decide first.
  The subagent's copies of each message and its last answer are kept in an index that grows with its conversation, so a decision or a save reads only the lines added since the last one.

- The agent stream's history source hands the same array of the active branch's messages, and only appends to it, while the branch only grows at its tip, as the publisher's page index needs; a branch move, a cut, or a runtime note that goes after a message it names hands a new array.
  The first watch's projection of the branch is made as the stream's walk of the whole transcript reads it, so the walk's slices of the event loop hold its work too.
  The stream records the entries a turn adds from the host's live branch view (`getBranchView`), not a copy, because it records after every message and a copy of a long branch takes milliseconds; it copies the branch before a first projection or a rebuild of the stream, whose writes into the session would grow the view under them.
  The look at what a transcript comes from reads the host's live list of entries (`getEntriesView`) for the same reason and keeps it no longer than the call; a host without that view gives a copy (`getEntries`).

- What a transcript comes from is `incomplete` until a proof makes it `none` or `sessions` (`src/transcript-sources.ts`).
  A wrong `none` shows somebody a conversation that is hidden from them, and nobody can take it back; an `incomplete` too many costs a reader one session.
  The proof is the whole chain: in each session of it the header has the id that the child names, the file is named for that id, no entry shows words of a session that no header names, and the last header names no `parentSession`.
  A header that does not fit, such as one whose `parentSession` is no text, proves nothing, and no statement keeps a session from being registered.

- Words that the host itself carries over make a source, and words that somebody writes anew are a message.
  A fork, a branch, an import, a resumed history and a plan that is approved into a new session are carried over: the text of the other session goes on there as it stood.
  An Envoy message, text that a person pastes, a prompt that an agent writes for another session, and what an extension or a client puts into a session that it opens are written anew: they can reach any running session at any time, so no list of sources could be complete for them.
  The host's memory is neither: it is a store that a session searches, as it reads a file or an issue, and what a store may give to whom belongs to the store.
  `PLACES` in `src/transcript-sources.test.ts` lists each place in the host's source that opens a session or starts a thread, with the words that go along and their sign, and a new version of the host needs that list read again.

- Four signs in the entries show words of a session that no header names: the import entry `foreign_session_import`, an entry id that begins as only the host's importers begin theirs, a `mode_change` with `approvedPlanFilePath` that no `plan` mode comes before, and `session_init`, which only a subagent's transcript has.
  The ids show an import whose entry was damaged, since the host drops a damaged entry when it writes the file again.
  A session that made its plan itself has the `plan` mode first, so the entries are read in their order from the start, and the host's list and each file of the chain go through the same function.
  A subagent's transcript can get a new id whose header names the parent and not the subagent's former id.
  The transcript of an advisor holds the words of the session it watches and shows none of the four: only its file, which is not named for its id, tells it from a session of its own.

- A statement about a session that names no parent is looked at again at each message and before each answer.
  The host announces the new session for an approved plan first and writes the approval and the plan into it after that, so the session says `none` while it is empty and then names the session that was left.
  After a restart nothing names that session, so the statement is `incomplete`.
  Each of the other three signs makes the statement `incomplete` without the session that was left, since those words do not come from it.

- The session's own part of that chain comes from the host's manager (`getHeader`, `getEntries`), since a host that keeps its sessions in a database, as in a Legion pod, has no file of them.
  The host's list proves nothing where the host left out a record that it could not parse, refuses to give its entries, or has closed the session and emptied the list.
  A host that does not count the records it left out has its session's file read instead.

- The parents' part comes from their session files, which the plugin reads itself.
  The host's own reader of a header stops after 4 KB, where a long list of directories can still hide the parent, and a branch of an imported session holds the other agent's words without the entry that says so, which stands behind the message where it left: only its parent's file, read whole, shows it.
  The host finds a parent that is named by its id alone or that moved (`pi.pi`), and an id that two files have proves nothing.
  A parent that is in a database alone cannot be read, so a fork of it is whole only in the process that made the fork, and `incomplete` with the parent's id once it is resumed.
  A session whose header names the session that was just left takes over that one's proof only where its own entries, read whole, and the name of its file show nothing else; otherwise it is read as any other.

- A session without an entry, or that the host keeps in memory alone (`--no-session`), proves something only where the plugin saw it begin.
  It began in itself where the host says that a session starts, its header names no parent, and each of its entries is of a kind that is known to hold no words.
  A branch of a session that the host keeps in memory has no `parentSession`, so the plugin takes the session that it left at `session_branch`, as far as that one was proven.

- The first registration of a session waits for the files that its chain still needs, at most `TRANSCRIPT_SOURCES_WAIT_MS` and once for each session.
  A parent that cannot be read must not keep a session from being reached: the registration then says `incomplete`, and the next two try the chain again without waiting.
  They try no further, since a parent that is gone would be searched for in the whole session store at every heartbeat.
  Whenever a longer list or a proof comes after a shorter list was stated, the session sends its state again and registers again.

- A history request reads a subagent's record only through the cursor the session made for it when the session's own `task` lifecycle event named that record for a subagent the session listed (`src/agent-stream-work.ts`, `src/subagent-transcripts.ts`, pi-shared's `src/agent-stream-children.ts`).
  The cursor is a random token, not a path, so a request from a browser can only choose among the subagents the session has listed, and any other cursor of that form gets no answer; a move to another session, but not a fork of the whole session, forgets every cursor.
  The record is read through the session's own storage (`sessionManager.getStorage()`), whose keys are paths that need not exist on the disk, as in a SQL store.
  It is read from where the last read stopped, in windows of 8 MiB, or more for a longer line, and it follows the leaf Oh My Pi would load (`activeLeafId`).
  Each window starts with the last line already read; when that line is no longer in place, the record was rewritten, and it is read again from its start.
  One request does that at most three times; when the line is missing once more, it gets no answer.
  A record that is no longer where the event named it is read from the session's present folder, as `/move` takes the records along.
  A record the store has in neither place (`ENOENT`) reads as empty when nothing of it was read before, and any other failed read gets no answer, so a fault of the store never shows as an empty transcript.
  At most four subagents keep a parsed record and a ready page index in memory, and none past a minute with no read.

- A page of a subagent's record says what the session says of itself, and what the record brings besides (`subagent` in `src/transcript-sources.ts`), since the page goes out as the session's.
  The record's header decides: a parent that is the session, or that the session names already, brings nothing, and any other parent is followed as a session's own is.
  A page of a record that the store does not have yet, and a page of a session that has no file, says `incomplete`, also where the session says `none`: without a header, or a file to compare its parent with, nothing shows what the record brings.
  The session's id stands in no such list, and the session's own statement takes nothing over from a subagent, whose result reaches it as a message.
  Every subagent's record has a `session_init` and is named for the agent, so neither counts against the record itself, and both still count against a parent behind it.
  A stored record can be that of a subagent that ran on another session (`seance`).
  It holds that session whole, and its header names the session twice: by its id as `parentSession` and by its path as `seanceSource`.
  Such a record that moved to a file of its own can have the session as its `parentSession` and keeps `seanceSource`, so where the two differ the page says `incomplete` and names the consulted session.
  The statement belongs to the read that gave the page its rows and is made when the page is, so a record that is replaced in between never puts its statement on the old rows.
  The files behind a record are read once for as long as the record is held, since a consulted session can be long, and again when the session's id or its file changes, since the record's parent is compared with both.

- The bundle loads on our pinned fork and on upstream Oh My Pi, each of which refuses a whole extension for one statically imported name its module lacks, and upstream also for a dynamically imported `@oh-my-pi/pi-tui/` subpath it does not serve.
  So the message renderer returns rows drawn at a width, the one form both hosts take, and imports nothing from `@oh-my-pi/pi-tui` statically; the pack check (`scripts/pack-check.sh`) holds the packed bundle to what upstream serves (`scripts/host-exports.json`), and the `*-omp` suites load the extension in the fork `.omp-pin` names.

- On Linux, at load, before Oh My Pi takes the snapshot of `process.env` it builds every command's and every service's environment from, the extension sets `OMP_SERVICE_REQUESTER` to name its own process, `<boot id>:<pid>:<start ticks>`, over any inherited value (`src/service-requester.ts`).
  agent-secrets-helper signs a service under Oh My Pi's service broker as the session of the process that value names, so the services this process asks for name it rather than a value it inherited; where `/proc` cannot name it the value is empty, which the helper refuses.

- While turn admission is closed (`src/admission-socket.ts`), no Envoy code starts a turn, and neither path answers a message that arrived after the close.
  The relay's `ConsumerDelivery` holds those frames without `received`, `done` or `nak`, so the listener's consumer does not move past them; a frame taken before the close may still settle.
  On the native path envoy-client's mail host holds the messages (`turnAdmission`, "Session mail host" in its `ARCHITECTURE.md`), and Envoy keeps each of them open.
  A session that moves between the paths meanwhile leaves its held messages to the other path, which holds them too.
  Every other Envoy turn start (a card wake, an ask self-check or reminder, a failure notice, a subagent revival, a hand-back of a card that starts a turn) waits in the gate until `open`, and counts as busy meanwhile.
  Only the top-level session serves the socket; each subagent session's instance reports its own host work to it over one `BroadcastChannel` (`src/actor-work.ts`), and a subagent that does not answer makes the answer an error, never idle.

## Build and deploy

`scripts/pi-plugin-prepack.sh` packs the Oh My Pi plugins: for this one, the entry, the form reader and the `dispatch` CLI bundled into `dist/` with every dependency but Oh My Pi's host packages, and the skills of `skills/` it ships (root `ARCHITECTURE.md`, "Skills, in `skills/`").
The form reader, `dist/ask-form-question.js`, holds the HTML parser that reads an `ask` form's question; `src/omp-tool-kinds.ts` loads it with `require` of a path built at run time at the first `ask` call it shows, so a start does not load the parser and Oh My Pi's extension loader, which parses every file the entry names by a literal specifier, does not parse it.
`src/omp-tool-kinds.ts` declares the reader's type itself rather than import it, since in a checkout the loader also parses a file that a type-only import names.
The release workflow (`.github/workflows/release.yaml`) points the manifest at the bundle in a tree it discards, packs, publishes to npm and tags `pi-envoy-v<version>`; nothing commits a version.
A session installs it with `omp plugin install @sjawhar/pi-envoy`, the worker image carries it, and this checkout's root `package.json` loads the source entry (`README.md`, "Published package").

## Where to start

- `extensions/envoy.ts`

- `src/registration-state.ts`

## Component notes

- `.dispatch/architecture/pi-envoy.md` at the repository root: the Oh My Pi Envoy plugin.
