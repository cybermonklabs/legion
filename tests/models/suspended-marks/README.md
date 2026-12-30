# The mark of a suspended session

An owner, the runtime that runs agents, marks its agent's session when it suspends the agent.
Fan-out and the role service answer whether anything waits for the agent, and the owner freezes it only when both say that nothing does.
[`suspended_marks.qnt`](suspended_marks.qnt) holds the protocol between them.
Each part can pause, stop or lose a store between any two of its steps.
The records are those of `packages/contracts/src/envoy-native-marks.ts`.

## What it holds

- **Processes:** an owner with its successor (`P`, `Q`), a second owner (`S`), two processes of fan-out that own one slice one after the other (`F`, `G`), the role service, the read service and an operator.

- **Sessions:** `a`, which two agents use one after the other, and `b`, the second owner's.

- **Stores:** the marks, fan-out's answers, the role service's answers, the mailbox, the log and the places, which say how far each session has handled its mail.
  Each has an identity and a sequence.
  A loss empties the store, gives it a new identity and starts its sequence again, but for the marks: see "Assumptions about the other parts".
  Each can be lost alone, all can be lost together, and so can fan-out's store with the mailbox.
  The log can also come back from an older backup.
  The servers can lose a mark or a "waits since" that was the last write of its store, under the same identity, and tell nobody.
  A mark can also become a value that nobody can decode, whatever it held before.
  The key then has the value from before that write, and a server that is behind can still show the lost one.
  Fan-out can also get no answer from the store of marks for a time, as while it has no leader.

- **What an answer is good for:** it stays until its service finds the end of the mark that it names, or an operator's word that the owner is gone while no mark stands.
  A missing mark, an older one or a later one says nothing about it, since the servers can have lost the mark, and then the answer is all that is left of the suspend.
  No other mark gets an answer meanwhile.
  Once the agent works and its mark is over, the owner looks at both answers, and owes the end of an answered mark again as long as an answer to it is left.
  Until none is left, it begins no other suspend.
  The record asks for the two looks that prove it, and an answer that any process finds takes that question away.

- **An operator** can end the suspend of a session whatever mark stands, also where none does.
  The owner notes the time of that end before it writes its own over it, so the same end counts once, also where the servers bring it back.
  An operator can also say in `complete` that the owner is gone.
  Then no service says any more that nothing waits, and an owner that is back takes that word away before it does anything else.

- **Fan-out's answer:** its write names the answer's own revision and nothing else.
  So a former owner of the slice can still write an answer that it judged before the takeover, as long as the new owner has written none.
  The new owner's write is refused then, and it looks again.
  A removed answer leaves a marker, which goes after an hour.

- **Steps:** each read that decides and each write is a step of its own, except those that "What it leaves out" names.
  A write names the revision that its process read, and the store refuses it once the key has changed.
  The owner's record refuses a write in the same way once another process has changed it.

- **The owner's looks:** the owner asks for one key at a time, and any server can answer.
  So a look brings the key's value, an older one, or nothing.
  What the owner's reader brings is judged like a look, and what it does not bring says nothing.
  The owner judges each value by the agent's record alone, and remembers no key.
  Its reader can stop before a block of the store that its server cannot open, and then it brings no mark at all.

- **The owner's record:** it names a mark before a process writes it, as the open one beside the mark in force.
  It holds each end by somebody else that the owner has to write again, also one of a mark that it does not name, before a mark goes over that end.
  An end of either one ends the suspend.
  A suspend that is in progress has one mark, which one process writes once.
  Where a look does not show that mark, the suspend is given up.
  The mark of an agent that sleeps or starts is written again until it stands.

- **The repair after a loss of the marks:** each process of the owner reads the identity of the store at the start of a pass, and remembers it.
  The record of an agent says in which store its mark was set, and a mark of another store is written again.
  A process writes `complete` once the record allows it: the agent works, its suspend has ended or has no mark in force, or that mark stands in the store that the process knows.
  Right before a write of a mark or of `complete`, the process asks for the identity again.

## What is searched whole, and what by chance

- **Whole:** [`suspended_marks_small.qnt`](suspended_marks_small.qnt), at the deep depth.
  It has session `a`, any number of suspends, both processes of its owner, one message and one loss.
  Four searches share it, one for each kind of loss, and together they go through its orders, since an order has one loss at most:

  | Model in the manifest | Its loss |
  | --- | --- |
  | `suspended-marks-small-store` | the store of marks |
  | `suspended-marks-small-mark` | the last mark in it, without a word |
  | `suspended-marks-small-damage` | a mark that nobody can decode any more |
  | `suspended-marks-small-record` | a record of the owner that comes back from before the suspend |

  Each of them has a witness that its loss happens.
  The owner's processes can pause or stop before each of their writes, and the services act in one step each.
  A soft claim is asked for in every state, and each of its reads sees that state.
  Both processes begin acts, in any order, and either can begin one while the other pauses within its own.
  They are alike, so the short form tells them apart only by what they do and know.
  TLC goes through the states that these steps reach, the nearest first, and takes states as one that differ only in what no later step reads.
  So it searches a short form of each state (`plain`).
  The run passes only once it has seen each of them.
  Where its time is over before that, it fails with the time-out, and has shown nothing of the states that lie further.
  That merging takes one thing for granted: ids and revisions are compared only for being the same, never as higher or lower.
  That the short form leaves out nothing else is tested, and not proven.
  The model `suspended-marks-small-form` takes the same steps in the full form.
  At each state it asks whether each step from the full form is matched by one from the short form (`lacksNoStep`), and the other way round (`addsNoStep`).
  A step that the short form lacks could hide a fault.
  Both compare the short forms of what a step leads to, so neither sees what every short form leaves out.
  `endsAlike` can see that: it compares what both forms break once every part runs.
  A random order seldom reaches a state where the short form needs one of its rarer rules.
  So some orders begin at or near such a state, and [`suspended_marks_form_test.qnt`](suspended_marks_form_test.qnt) compares the two forms at each of them.
  A planted fault for each takes the rule away.
  Five properties cannot break there, since it lacks the acts that they judge: `workingKeepsRole`, `lateEndHarmless`, `listStays`, `wakesTold` and `othersEndStays`.

- **By chance:** everything else.
  A search takes random orders of steps from the start states in `WORLDS`, each with the acts that `SCENES` allows it.
  Each start state is reached by the model's own steps and lets begin only the acts of its scene, so a short search goes deep.
  One begins with a process that has paused over two suspends, and some join a loss with a suspend or with a takeover.
  What a random search does not find is not proved absent.

## Properties

| Property | What it says |
| --- | --- |
| `frozenMissedNothing` | No agent is frozen while a message waits that was sent before the mark of this suspend. |
| `frozenHearsMail` | Once every part runs, no agent sleeps while mail waits, without its list of topics, or without its mark. |
| `wakesBeforeTheMinute` | A copied message wakes its sleeping agent without fan-out's comparison of each minute, as long as no store has lost anything. |
| `markedKeepsRole` | No soft claim takes a role from a session whose mark stands or is unknown, or whose suspended agent has not signed in again, unless an end or an operator let the role go. |
| `workingKeepsRole` | No soft claim takes a role from an agent that has signed in and is not silent. |
| `endHolds` | A mark that ended stays ended in its store. Once somebody else than the owner has ended a suspend, no mark of that suspend is written again, for as long as the store holds that end or the owner has seen it. |
| `lateEndHarmless` | An agent's own end never ends the mark of a later agent. |
| `endNotRefusedForGood` | Once every part runs, no mark stands over an agent that works. |
| `listStays` | The read service never judges that a list may end while the session's mark stands or is unknown. |
| `startsAfterLoss` | Once every part runs, each agent that slept through a loss of the marks, the mailbox, the log, the places or its owner's record has been started. |
| `startsForCause` | No owner writes a mark anew over the one under which its agent sleeps, which would start the agent for nothing. A mark that came late to another store than the record names counts as lost, and its agent is started as after each loss. |
| `wakesTold` | An agent hears of mail that ended unread or was lost while it slept. |
| `answerStays` | No service removes its answer to the mark of a frozen agent, unless somebody had let that suspend go when the service read the mark. |
| `answersGo` | Once the store of marks answers, the record of each agent that works comes to rest, also beside a reader of the owner that stands still. Once that reader goes on too, no answer of it is left. |
| `othersEndStays` | The owner writes its own end over one that somebody else than an operator has written only under that one's id. Once every part runs, no such end is left beside an agent that works, and each one over which a mark of the owner went has been written again. |
| `foundEndsAfterAReport` | An owner that found a mark which its record did not name ends it only once the agent has reported since, also where an answer to that mark has come first. |
| `wakesWithoutItsOwner` | While no process of the owner runs, mail that comes for a frozen agent is answered "mail waits", also after a loss of its mark. |

"Once every part runs" is a state of its own: from any state of a search, each part ends the acts under way and makes its passes by the same steps, and nothing else happens (`settle`).
A store of marks that gives fan-out no answer stays so there, since mail has to wake its agent meanwhile.
The whole search looks at that state in every state that it visits, and a search by chance in every sixteenth step.

### The exceptions

`markedKeepsRole` leaves out two cases:

- **A mark that the servers lost without a word.**
  A soft claim can take the role until the owner's next pass, or until the owner starts.
  Such a loss also brings the mark before it back, and gives the lost mark's number out again.
  Where the servers then lose the end of that mark too, an older process of the owner that was about to end it can take the next mark away.
  A soft claim can take the role then until the owner has started the agent again.
  The model names the sessions of both cases in `quiet`, until their next mark.

- **A claim that read the mark before it was written, on an agent that was silent already.**
  `since` holds when the session's mark began to count.

The model judges no role after an end that is not "resumed".
An operator's word that the owner is gone lets go of a suspend that began before that word, and only while no mark of its session stands.
Such a session needs no role kept, no answer and no wake.
How soon a soft claim gets the role then is the role service's rule.

`endNotRefusedForGood` says that no process of the owner leaves a mark that its record does not expect, whatever it has read and however long it paused.
Four losses can still leave such a mark, since what said that it is over is lost with them:

- **The servers lose the end of a mark without a word,** so that the mark stands again.

- **A store of marks is lost with the end of a suspend in it.**
  A process that opened a mark of that suspend, and found an empty key, can then write it in the next store.
  That holds for the first mark of a suspend and for one that is written again after a loss.

- **The servers lose the last value of a key without a word, and give its number to the owner's end of the mark.**
  A process that had read the lost value and still has that mark to write then writes it over the end, and the store has nothing to refuse it by.

- **The owner's record comes back from before the suspend.**
  That holds until the next suspend begins, since that one has a whole record.

The owner finds that mark once its reader or an answer to the mark names it.
It then notes the mark beside its own in the record, and ends it after the agent's next report.
While the owner's reader stands still, the mark and the answers to it stay.
The model does not count that as proved: it names such sessions in `strays`, and demands the end as soon as the reader goes on.
A mark that stands beside such a record for any other reason breaks the property at once.

The servers can lose the last value of a key without a word, and give its number to an end by somebody else.
A write of the owner that was on its way over the lost value then lands over that end, which it has not read.

- **`endHolds` sets aside an operator's end that no process of the owner had saved before that.**
  The mark stands then, and the suspend goes on.
  Each other property still has to hold for such an order.
  This is a limit that is still open, not one that is accepted: `endAboutToBeLostUnsaved` counts it by itself.
  Each other end counts although a mark has gone over it: the suspend is over once every part runs.
  An operator's end that the write had read counts too: the fault `operators-end-is-not-saved` writes over one that the owner has read and not saved, and breaks `endHolds`.

- **`othersEndStays` does not ask for the reason of an end that the owner's own end has replaced so.**

`othersEndStays` also says nothing of an end that a record had noted, once that record comes back from before it.

### The record and the runtime

`sleeping` holds what the runtime shows, whatever the record says.
A record can come back from before the suspend (`restoreRecord`), and a suspend from before that can take effect after it (`doze`).
The owner compares the two in each pass, before it writes `complete`, and before it judges anything by a record that says that the agent runs or is suspending.
While the runtime gives no answer (`isBlind`), it writes no `complete`, and it does nothing by such a record.
It starts an agent that sleeps against its record, also one that it has started before, and no end of its own goes over a mark before that agent has reported back.
A report is a step of the agent's own (`report`), and one from before the record asked for it does not count.
`packages/envoy/marks/walk_test.go` checks that a start and a mark that was found each ask for one under a new id in the real record.
`markedKeepsRole` leaves out one case after a restore: the suspend takes effect after the pass, and nothing compares the two until the next one.
The model puts no bound on that time, so neither does this proof.
In production the next pass of a running owner comes within 30 seconds, and the agent's last heartbeat is less than 300 seconds old then.
Neither holds while no process of the owner runs, or while its runtime gives no answer.
A delayed suspend that finds the record suspended meanwhile, on the answers that the owner has kept, is explained by that and starts nobody.

The model leaves out what only the owner's program knows, and `packages/envoy/marks/markcheck` tests it on real servers: an agent under maintenance, one that is deleted, one without a row, and a runtime that gives no answer.
The tests of `packages/envoy/marks/markowner` have a runtime that lists some agents only.

`listStays` judges the read service, and a list can still end under a mark in two ways that it does not judge:

- **The read service is down for longer than the log keeps a list.**

- **The read service judged a silent session before its mark was set,** and the list ends by the log's age after that.

In both the agent has lost its topics, as after a loss of the log.
Fan-out then says that mail waits, so once every part runs the agent has been started and has stated its topics again (`frozenHearsMail`).

A loss of the role service's leases together with its keys of suspended roles belongs to the role service's own model.

## Assumptions about the other parts

- Each making of the store of marks draws its first number at random, one of 2^52.
  A write over a value of the store before it names one number there, and the server compares it once, when it arrives.
  So the chance that any of L such writes fits a key of the next store is at most L / 2^52.
  The model takes it that none does: the numbers of the marks go on over a loss.
  An owner's act, an operator's end and fan-out's end of a mark can then arrive in the next store, and each is refused there.
  The fault `store-starts-at-one` starts the numbers again.
  A write that found its key empty names no number.
  It lands late in the next store where the key is still empty, for a mark, an end and `complete` alike.

- The owner reads both answers in one step.
  The code makes two reads, and each can come from a server that is behind or cannot read the value.
  Which of those looks let a suspend begin, or a record rest, is the rule of `marks.Left`, and the tests of `packages/envoy/marks` and `packages/envoy/marks/markowner` hold it.

- Each other act of a service that was under way at a loss is dropped: a write goes out on the connection on which its revision was read, and the other stores come back only after each connection from before is closed.

- Each change of the owner's record is one write on the condition of what it read.
  The freeze and the start of an agent are such changes.

- The owner suspends an agent only after the agent has signed in.
  After a loss of the log the agent states its topics again at its next heartbeat, and the owner can suspend it before that.

- A sign-in writes a place where there is none, and one that names the present mailbox where the place names a lost one.
  A list names the log in which its session signed in, and a renewal keeps that name.
  Without it, a renewal in a restored log would hide from the agent that mail may be missing.

- A soft claim ends within 30 seconds, and a holder counts as silent after 300.

- A role message counts as sent when the role has its holder.
  A message that waited in the mailbox of a role before the agent took the role is a new message for the agent.

- The owner looks a second time at an answer that is missing or older than the one in its record before it starts the agent for it.
  The model starts the agent at once, which allows more orders.
  In the same way it starts the agent when the store refuses to take a missing mark again for the first time, not the second, and it writes an owed end after one look that finds no mark that stands, not after two.

- Only the owner's own end goes by its age, after 72 hours, and the server closes each connection of an owner within 15 minutes, for good.
  So an act of the owner that rests on a value from before the end writes nothing any more once the end has gone.
  An end by an operator or by fan-out stays until the owner has written its own over it.

- The store of marks has room.
  A full one refuses a mark, and its agent stays awake, or an end, which is tried again.

## What it leaves out

- One step copies a message and raises the session's newest number.
  A stop between the two is not modelled here.

- One step reads the last entry on the list's subject and the session's place.

- An outage of the read service that outlasts a session's place.
  Then neither a list nor a place is left.

- A message that the log loses by its age before fan-out copied it.

- A slice that still knows the log from before a loss, when that log has come back under another identity.
  In the model fan-out learns of a loss at once.
  The code asks the log for its identity again before it ends a mark.

- What a slice remembers of an answer that the servers have lost.
  The code writes the same answer again, also where the mark is lost too, and keeps the first time of a wait.
  In the model such an answer is gone until its mark is judged again.
  The tests of `packages/envoy/internal/fanout/marks` show what the code does.

- A call that gets no answer.
  In the code it holds back its own mark for 5 seconds, and any other for no longer than that.
  Where the session's record gives no answer, a new copy wakes the agent, though it may have handled that copy.
  In the model it is a process that stands still between two steps, or that stops.

- Several sessions of one owner.
  `complete` waits for each of them, and each of them is repaired by itself, which the tests of `packages/envoy/marks/markowner` show.

- A look at `complete` that brings an older value.
  The store refuses the write that follows from it.

- An agent that its owner deletes.
  The owner ends its mark as it does for one that works.

- A mark under a name that is not the session's owner, the move of a session or of a role group, and the switch that turns suspends off.

- A handover, the entry by which the mail of a replaced session goes to its successor.
  The search has none.
  Two scripted runs show what a mark over one gets: "mail waits", or the end where the handover repeats the session's own end.

- The mailbox of a session that this one replaced.
  Mail also waits while that mailbox is not finished, which the read service judges.

- Answers that nobody can decode.
  The owner begins no suspend beside such an answer, which the tests of `packages/envoy/marks/markowner` show.

- A value that a server cannot read.
  For the owner it is a look that brings nothing and a write that is refused, which the model has.
  Fan-out finds one when it reads each mark again, which it does every ten minutes.
  The tests of `packages/envoy/marks/markstore` show both against a real server.

## Faults

Each patch in [`faults`](faults) plants one mistake.
`manifest.json` names with it one scripted run, which needs exactly that mistake to break the property that the run ends on.
The runs of fan-out, the role service and the read service are in [`suspended_marks_test.qnt`](suspended_marks_test.qnt), those of the owner and of a soft claim in [`suspended_marks_owner_test.qnt`](suspended_marks_owner_test.qnt), those of its record in [`suspended_marks_record_test.qnt`](suspended_marks_record_test.qnt), and those of an operator in [`suspended_marks_operator_test.qnt`](suspended_marks_operator_test.qnt).
The checker runs the files side by side.
