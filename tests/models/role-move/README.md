# Role move model

This model states the rules by which a group of roles moves between the two sides that can serve it, the listener and the role service, and by which a move is given up.
It covers the note that says who serves, the cutoffs that keep late writes out, the steps of the mover, and the acts of both sides for messages and holders.
How the role service keeps a role and its messages without a move is the matter of [role-service](../role-service/).

## What stands for what

One role stands for the group.

- **Late writes.**
  An act reads first, and writes at any later moment.
  Nothing relies on a time.
  A process that dies is one that takes no further step, and so is a mover that dies.

- **Old notes.**
  An act goes by the note that stands, or by any older one that named its side.
  `last` keeps only the newest of those for each side, since a higher number never helps a rule to refuse.
  Until a cutoff is lost, a read of the note at the leader can be old too, so the cutoffs alone have to hold.

- **Old cutoffs.**
  A claim, a renewal or a release goes by the cutoff that stands or by none.
  One that can never stand again has the number `GONE`, whatever it was.
  A write that the store would refuse is left out in the step that writes the cutoff.

- **A cutoff that can be lost.**
  The leases keep three values of the cutoff of the holders, and the listener's records keep one.
  A loss takes the newest one, so that the one before shows again.
  Each write of a mover goes over the value that it has seen last, and is refused if another one stands there.
  A mover that finds no number may be a late one, and its lower number would hide the loss from everyone who reads it.
  So it first writes an empty value of its own, then it reads the note, and only then it writes its number over that value.
  Where nothing can be lost, all this is one step.

- **What an old note does not know.**
  A listener that goes by an old note does not know the place, so it could still give out what is done.
  `done` keeps those messages where the cutoff of the holders can be lost.

- **The records of the holders** have no revision.
  A write takes the chance to write from each act that has read the record before it.
  `heard` says that the caller has heard of its act.

- **A place in a store** is the number of the cutoff before it.
  So "up to the mover's own cutoff" and "done by the place" compare two numbers.
  The step that opens a side takes out what is done, and the listener takes no other message out without a word.

- **The lane and the subjects.**
  At the listener a message lies in the lane of the role or on the subject of one session.
  If the listener takes it over for another holder, it lies in the new place alone, since the record of the takeover shows that the old one is done.

- **Two different records under one number.**
  `apart` says that none of them counts yet, and that no move has opened a side since.
  Each side may have served by its own record, so each one has a holder and messages of its own.
  The clock gives the epoch of a new holder, so a claim on one side has a higher epoch than an earlier one on the other.
  A start first holds back both sides, and settles on the side that the group leaves who holds the role.
  The other side can have unread messages that only an earlier move brought there.
  They come to the side that the group leaves too, since the move takes each copy of an earlier one away.
  Then the start writes step 1.
  Its numbers are its own.
  Where nobody holds the role then, what a session heard before counts no more, since it learns so at its next call.
  Two such starts can choose the same number, so in the stores of the holders a mover knows its value by the revision, which `by` stands for.

- **Step 9 at the service** is done by the next start, if the mover has not done it.
  That is later than a mover does it, and nobody reads there meanwhile.
  Only where a holder has today's client it is a step of its own.

- **A message that was read** leaves each store at once.
  What is left of it could only come a second time.
  Where a setting has `receipt`, the service first notes the receipt in the outcome, and deletes the copy later.

- **A copy of the service at the listener** has the era of its copy in the mailbox.
  That stands for its id, since each try makes the ids of its copies anew.

- **An end at the listener** is a mark in the lane and then the notice, as two steps.
  At the service it is one step.

- **A lost answer.**
  A sender can hear nothing of a message that was stored.
  Such a message can move or stay, and no property asks for it.

- **`said`** is what the look of the last step said, or the side that gave a message out.
  It is for a person who reads a trace and for the replay.
  No rule and no property reads it, and the checker's view leaves it out.

## Properties

| Property | Claim |
| --- | --- |
| `noMessageIsLost` | Each message whose sender heard `stored` was read, or its sender heard of its end, or it stands on the side that serves, and in a stop on the side that the group leaves. It never waits there behind something that cannot go out. |
| `noMessageComesLate` | No message comes for the first time after a newer one. A message is newer than another one if its first send began after the sender of the other one had heard `stored`, or if it was stored behind it in the same place. The mail of a former holder is left out, and so is every start with two different records. |
| `oneHolder` | The session that last heard that it holds the role is the holder on the side that serves. |
| `noMessageAtAFormerHolder` | No message goes to a session after another one has heard that it holds the role, or after its own release. |
| `noMessageEndsAndGoesOn` | No message of which the sender heard an unread end lies on the side that serves. Every start with two different records is left out. |
| `noMessageEndsDuringAMove` | No end begins by a note with a start time. |
| `noReadMessageEnds` | No sender hears of an unread end of a message whose receipt was taken. |

## Settings

`SETTINGS` bounds one behaviour: the acts that begin, the tries of a mover, and the stores that can lose their cutoff.
Give-ups, receipts, and the steps of what has begun have no bound.

Fifteen entries of the [manifest](../manifest.json) share this model, so that each part ends within five minutes.
An entry claims only the rules for which it finds a planted fault.

| Entry | What `ci` does | Rules that it claims |
| --- | --- | --- |
| `role-move` | Takes samples of all settings but those where each message lies on both sides | `noMessageIsLost`, `noMessageAtAFormerHolder`, `noMessageEndsAndGoesOn`, `noMessageEndsDuringAMove` |
| `role-move-runs` | Takes the scripted runs of `role_move_test.qnt` | All but `noMessageEndsDuringAMove`. The runs find the faults. The few samples that the entry takes too would find none |
| `role-move-plain` | Visits every state of the settings where nothing is lost and sessions claim the role | `noMessageIsLost`, `oneHolder`, `noMessageAtAFormerHolder` |
| `role-move-plain-mail` | Visits every state of the settings where nothing is lost and nobody claims | `noMessageIsLost`, `noMessageComesLate`, `noMessageEndsAndGoesOn`, `noMessageEndsDuringAMove`, `noReadMessageEnds` |
| `role-move-sends` | Visits every state of a smaller form of the setting where a new message comes beside a claim | `noMessageIsLost`, `noMessageComesLate`, `oneHolder`, `noMessageAtAFormerHolder` |
| `role-move-sends-ends` | Visits every state of the settings where a new message comes beside an end, and of those where each message lies on both sides | `noMessageIsLost`, `noMessageComesLate`, `noMessageEndsAndGoesOn`, `noMessageEndsDuringAMove` |
| `role-move-nobody` | Visits every state of smaller forms of the settings where nobody holds the role at first | All but `noReadMessageEnds` |
| `role-move-lost` | Visits every state of the settings where a cutoff is lost and no new message comes | `oneHolder`, `noMessageAtAFormerHolder` |
| `role-move-lost-sends` | Visits every state of the setting where a cutoff of the holders is lost and a new message comes | `noMessageIsLost`, `noMessageAtAFormerHolder` |
| `role-move-lost-mail` | Visits every state of the setting where a cutoff of the messages is lost and new ones come | `noMessageIsLost`, `noMessageComesLate` |
| `role-move-lost-movers` | Visits every state of a smaller form of the setting with three movers and a lost cutoff: a claim, and no message | `oneHolder` |
| `role-move-lost-movers-mail` | The same for the form with a message and no claim | `noMessageIsLost` |
| `role-move-records` | Visits every state of the settings where no new message comes after two different records | `noMessageIsLost`, `oneHolder`, `noMessageEndsDuringAMove` |
| `role-move-records-sends` | Visits every state of the settings where one comes | `noMessageIsLost`, `oneHolder`, `noMessageAtAFormerHolder`, `noMessageEndsDuringAMove` |
| `role-move-small` | Visits every state of smaller forms of the setting with copies of the service | `noMessageIsLost`, `oneHolder` |

Each setting has two movers but for those that name three, and starts at the side where its messages lie.
After two different records `m1` lies at the listener and `m2` at the service, in `two records after a move` as the copy of a finished move.
A message that is read is gone from both sides in the model, so no setting has one that was read at one side and lies unread at the other.
The tests of the package have that case.

| Setting | What begins | What it is for |
| --- | --- | --- |
| `messages` | Two sends | A send that stands still, a copy of an earlier try, and the order of two messages |
| `claims` | Three claims of two sessions | Two sessions that claim beside a holder, on both sides |
| `releases and renewals` | Three claims, renewals or releases | A holder that releases its role or renews it while a mover copies the record |
| `a message and a claim` | Three sends, claims or releases | A message on the subject of a session, a takeover by another one, and a release with a message unread |
| `a way back` | Two ends, with two messages in the mailbox | The lane after a way back, and a copy whose message ends at the service meanwhile |
| `a way back with a receipt` | An end, with two messages in the mailbox that the holder reads | A receipt that the service has noted, with the copy still in the mailbox |
| `a way back with a send` | Two sends, with one message in the mailbox | A new message behind the copies in the lane |
| `ends` | Two ends, with two messages in the lane | An end that has begun when the stop comes |
| `an end, and each message on both sides, from the listener` | An end, with two messages on each side, which their sender stored at both | A message that has ended at the listener and lies unread at the service |
| `an end, and each message on both sides, from the service` | The same | One that has ended at the service, where its copy is gone, and lies unread in the lane |
| `one record, a send and a claim` | A send and a claim, with two messages at the holder | A new message beside a new holder |
| `one record, a send and an end, from the listener` | Three sends or ends, with one message at the holder | A new message beside an end at the service, after the move |
| `one record, a send and an end, from the service` | Three sends or ends, with one message in the mailbox | The same before a way back |
| `one record, nobody holds, from the listener` | Three claims, sends or ends, with one message in the lane | An end that has begun at the listener beside a new message, and the first claim |
| `one record, nobody holds, three moves from the service` | Three claims, sends or ends, with one message in the mailbox | An end that stands still over two further moves, and a copy that comes back to the side where it began |
| `copies of the service` | One claim, with two messages in the mailbox | Copies for a holder with today's client beside the listener's own messages |
| `a lost cutoff, two claims` | Two claims or renewals, one lost cutoff of the holders | The look where no cutoff stands |
| `a lost cutoff, a message` | A send and a claim, one lost cutoff of the holders | A message that is given out where no cutoff stands |
| `a lost cutoff, a way back` | A claim, with one message in the mailbox, one lost cutoff of the holders | The three values that the leases keep |
| `a lost cutoff, three movers` | A claim, with one message at the holder, one lost cutoff of the holders | Two late movers, of which one finds the empty cutoff of the other |
| `a lost cutoff of messages` | Two sends, one lost cutoff of the messages | A move after such a loss |
| `two records, claims` | Two claims of three sessions, with a holder on each side under one epoch | Who holds the role after two different records, wherever the newer holder is |
| `two records, messages` | Two ends, with one message on each side and a holder at the service alone | What lies unread on both sides, and an end that has begun on the receiving one |
| `two records after a move` | Two ends, with one copy of a mover on each side | Messages that only an earlier move brought to their side, and the end of one |
| `two records, a send and a claim` | A send and a claim, with one message on each side | What goes by one of the two records while a start holds back both sides |
| `two records, a send and an end` | Three sends or ends of one message, with nobody at the listener | A message that its sender stores on both sides and that one of them ends |
| `two records, a send` | Two tries of a send, with one message on each side | The same without the claim |
| `two records, a claim and nothing unread` | A send and a claim | The same without what lies unread |
| `two records, a lost cutoff` | A claim, one lost cutoff of the holders | The empty cutoff that comes first, also while a start holds back both sides |
| `two records, three movers` | Nothing, with one message on each side | Two starts that hold back both sides beside a third one |
| `two records, releases and renewals` | Two claims, releases or renewals, with a holder on each side under one epoch | A release on one side and a renewal on the other one |

Six settings are too large for a check: `one record, a send and a claim`, `copies of the service`, `a lost cutoff, three movers`, `two records, a send and a claim`, and the two where nobody holds the role.
`ci` visits every state of smaller forms, with fewer claims, messages or acts.
**`deep`** visits every state of all six as they stand in the table, and takes more samples of all settings.

## Planted faults

Each patch in `faults/` leaves out one rule, and breaks the property that the [manifest](../manifest.json) names for it.

| Rule that the patch leaves out | Patch |
| --- | --- |
| A message carries the condition on the cutoff | `send-without-its-condition` |
| A claim, a renewal and a release are followed by the look | `no-look` |
| The look of a claim reads the note too | `look-without-the-note` |
| The receiving side gets cutoffs too | `no-cutoffs-on-the-receiving-side` |
| The leaving side is cut off before the mover copies the rest | `copy-before-the-cutoffs` |
| Each try takes a number of its own | `no-number-of-its-own` |
| The mover reads the note in step 2, and before its number goes over its empty cutoff | `no-look-at-the-note` |
| A mover writes an empty cutoff of its own over one that it finds | `foreign-empty-cutoff-taken-over` |
| It empties the receiving side only up to its own cutoff | `emptying-without-its-limit` |
| It removes there only what a mover has copied | `emptying-takes-unread-messages` |
| After two different records the higher epoch says who holds the role, and the same one on both sides says nobody | `holder-of-the-leaving-side` |
| After two different records the copies of a finished move come to the side that the group leaves | `copies-of-a-finished-move-not-settled` |
| It writes a holder on its own cutoff, and not on what the record said before | `holder-written-by-its-revision` |
| The listener passes over a message by the place, and not by the name of the side | `side-in-place-of-the-place` |
| On a way back the place names the void copies | `void-copies-not-named` |
| The notice of an end carries the condition on the cutoff | `notice-without-its-condition` |
| Nobody gives a message out without the test of the note and the cutoff | `given-out-without-the-test` |
| A copy of the service and a message of the listener never wait for each other | `copies-of-the-service-in-one-queue` |
| A new message goes behind what waits in the lane | `send-past-the-lane` |
| No message ends for its age while the note has a start time | `end-during-a-move` |
| A mover sends no notice for a message whose receipt was taken | `notice-for-a-read-message` |
| A mover asks the side that the group leaves which messages have ended there, and copies none of them from the other side | `outcome-not-asked` |
| A message that has ended at the listener goes at the service too, also one that its sender stored there | `ended-message-left-at-the-service` |

Samples or a whole search find a counterexample for each patch that `role_move_test.qnt` does not name.
For the others that file holds the order of steps as a scripted run, since chance seldom meets it.
The run passes on the model, and on the patched model it ends with the broken property.

## The rules follow the model

`TestTheRulesFollowTheModel` in [`modelreplay/rolemove`](../../../packages/envoy/modelreplay/rolemove/) takes traces of `role_move_replay` and of `role_move_replay_mover`, where movers step more often, so that moves end.
It gives the state before each step to the function of [`rolelease`](../../../packages/envoy/rolelease/) that decides such a step, and compares the decision with what the model did.
No store and no server runs.
A step shows only what a rule allows.
So `role_move_replay` also asks single rules about any note and any cutoff between the steps, and the test compares each answer.

| Step | Function |
| --- | --- |
| An act begins, or a message is given out | `MayGoOn` |
| The look after a claim, a renewal or a release | `Look` |
| A mover opens a side, and messages at the listener are done | `Place.Done` |
| An end begins | `MayEndForAge` |
| A replica gives a stop up | `GiveUpStop` |

The model has no call that one side passes on to the other.
The test asks `RouteCall` only where its answer follows from that of `MayGoOn`: serve, keep, read the leader, and unknown.
The replay leaves the rest to the tables of `rolelease`: receipts, refusals and heartbeats, a store that cannot be read, the second after which a stop is given up, and the clocks and the lower place of `Place`.

## The steps follow the model

`TestTheStepsFollowTheModel` in the same package gives the state before each step of a mover to `Next` of [`internal/rolemove`](../../../packages/envoy/internal/rolemove/), as readings of both sides and of the records.
It compares the write that the function wants with what the model's mover did: the cutoffs and their numbers, the copies, the notices, the deletions, the holders, and each record.

- The model's mover can still write after another one has begun, since each write can be late.
  The function decides on what it reads, so there the test asks only that it neither stops the group nor opens a side.
- A start takes its number from the clock, and in the model it is the next one.
- Where no cutoff of the holders stands, the function always writes an empty one first.
  The model does so only in the settings that can lose one.
- After a move to the service a listener of an older release starts.
  It knows no place and no cutoff, and gives out what the marks of the lanes leave open.
  The test holds step 9 to leaving nothing open.

## What the design accepts

After two different records a move can be given up before it has opened a side.
The side that the group was to leave serves again then, and what senders stored on the other side waits there unread.
Nothing of it is lost: the status of the group names it, and the next move that opens the other side takes it along.
`stopGivenUpAfterTwoRecordsTest` in `role_move_test.qnt` shows both.

After such a start two rules have an exception, and in every other start they have none:

- A message that waited at the one side can come after a newer one that the holder read at the other side, against `noMessageComesLate`.
  `olderMessageAfterTwoRecordsTest` shows it.
- A message that both sides had can end at the one side and still be given out from the other, against `noMessageEndsAndGoesOn`.

`oneHolder` and `noMessageAtAFormerHolder` need none, since the model says which of two answers counts: the one to the claim with the higher epoch.
So a session that released the role at the one side still holds it if its claim at the other side is the newer one.

`role-move-plain` and `role-move-plain-mail`, where every start has one record, find a planted fault for each of these four rules.

A send can stand still over a whole move.
If the cutoff that would refuse it is lost after step 10, its message lies unread at the side that the group has left, until its age ends it there.
`acceptedLossTest` in the same file shows this order of steps, and that `noMessageIsLost` does not hold in it.
No setting of the searches has it: there a loss of a message's cutoff leaves no send under way.

## What the model leaves out

- **Step 10,** the second look ten minutes after the switch.
  It is for the two cases that the design accepts: a cutoff of messages that is lost while a write is under way, and a lost cutoff together with an old note at the leader.

- **Receipts as acts of their own.**
  One that arrives during the stop or after it can bring a message a second time.

- **The confirmations and the marks of the log** that say what was read at the listener.
  A message that was read is gone here.

- **An edge listener,** which cannot write a lane, and the hand-off to a daemon.

- **Refusals, and the condition of a claim on a revision.**
  The model of the role service has the first.

- **How the two stores of the note catch up.**
  The mover counts a step once both of them have it.

- **The order of messages from both sides** after two different records.
  Nobody can say which of them was first.

- **What the service knows as read after two different records.**
  The model copies back each message that only an earlier move brought to the other side.
  The mover asks the service first, and leaves out what was read or has ended there.

- **An end at the service whose notice is out while its copy still stands.**
  The model takes the two as one step.

- **A copy that no server can read.**
  Nobody can delete one, and the tests of `internal/rolemove` have it.

- **A leader that has lost messages,** and one that lists a copy and cannot delete it.
  Each leader here has all that was stored. The tests of `internal/rolemove` have both.

- **A copy or a deletion of the mover without an answer.**
  Each one here lands in its step or never. The tests of `internal/rolemove` have those that land after the move.

- **Texts, projects, principals, ids and sizes.**
  None of them can break one of these properties.
