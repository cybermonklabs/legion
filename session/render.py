import sys; sys.path.insert(0,'/legion/scratch/tmp/t9024/session/doc')
import statements as st
B={
"given":"One that takes all below its number for handled",
"order":"One that gives 42 first, with 41 lost",
"once":"One that forgets the open calls at a new `mailbox_id`",
"rights":"One that gives the rest of the old page on the new connection",
"live":"One that looks at `before` alone; and one that reads for each live copy",
"as it is":"One that takes the whole page for unreadable; one that opens a kind that it does not know",
"put off":"One that gives it again from memory on a new connection; one that never gives it again",
"read":"One that waits for the next heartbeat; one that reads at each heartbeat",
"reach":"One that reads without `reach`; one that forgets the number of a copy that a reset dropped",
"after":"One that asks from its old number after \"not now\"",
"first answer":"One that takes in both different answers",
"place":"One that names the highest that is handled; one that waits with the receipt until the next copy comes",
"handled":"One that names the copy it refused; one that names the place",
"first page":"One that sends the waiting receipt at once on the new connection",
"refusal":"One that refuses before the save; one that waits for `refused` for ever after `not_here`",
"gap":"One that confirms on delivery; one that reads only for a higher number",
"sign-in":"One that reads first; one that sends the change with the sign-in; one that stops at `changed`",
"wish":"One that strikes the change when the answer arrives; one that ends the newer wish with the older answer",
"whole list":"One that sends the whole list at each start; one that sends it before the mark is saved",
"save":"One that saves the list without its number; one that never repeats a failed save",
"told":"One that tells a taken-off topic at each heartbeat; one that is silent about it",
"list in the end":"One that sends its whole list over another program's",
"add back":"One that asks the host only after `no_list`; one that holds the sign-in for a later list's save; one that signs in although nothing was owed",
"the mark":"One that never ends it; one that ends it with the first gap; one that takes a word that is not saved yet for the end",
"waits":"One that repeats at once; one that waits 5 minutes; one that waits 30 days",
"one at a time":"One that sends a receipt for each copy",
"heartbeat":"One that names the last buffered copy; one that drops the whole answer for a bad mail part",
"standstill":"One that counts anew on each connection; one that stays silent since heartbeats answer",
"stop":"One that starts the next copy; one that waits past the bound",
"end for good":"One that answers a late heartbeat with its whole list",
}
own={"list in the end":"No single sentence: the sum of rules 7 and 10. Cases FO3, FO4, FO14"}
o=[]
w=o.append
w("""# Shared runs of session mail: what they judge

From INFRA-9024's tester. Written before the judge and before the tester had read the core of either library, from version 34 of the case list. Brought to [version 46](dispatch://INFRA-9025/artifact/session-mail-library-cases-md@v46) and [version 58 of the calls](dispatch://INFRA-8632/artifact/session-mail-shapes-md@v58). [The decision on the runs](dispatch://INFRA-9024/comment/20bfc0e0-5fb7-4d89-9707-ee4c619a9e2c).

## In short

- **%d statements, each with two halves:** what a library must not do, and what it has to do, by when. A run fails on either half.
- **Each rule has a broken client** that this rule has to find, by its own words. If you take any one rule out of the judge, a broken client is no longer found.
- **Nothing helps a library out of a run.** After the last step the service answers what the library asks and does nothing else: no extra message, and no heartbeat but the library's own. A read that is owed is due after 1 second, so a heartbeat 90 seconds later can't hide it.
- **The first step speaks version 58 and the own mailbox.** What it can't express stands in the last table, with the field that it needs. Nothing is dropped.

## By when

| Word | Meaning |
| --- | --- |
| at once | Within 1 second after the last thing that stood in the way has gone. The shortest wait of the service is 1 second too, and an answer takes 0.1 |
| after 5 seconds | Between 5 and 6.25 seconds: a \"not now\", a failed `save`, a call given up |
| a named wait | Not before it is over, and at most a quarter later. Under 1 second counts as 1 second. A day is the most, the random part included |
| own pauses | 5, 10, 20, then 30 seconds, each at most a quarter longer. A new connection allows one call at once |
| standstill | Told between 120 and 130 seconds after the first of it |
| the end | Within the bound that the host gives, or the library's own |

**A receipt is due at once.** \"The next one collects\" speaks only of the time while one is open or a pause stands ([INFRA-9025's architect](dispatch://INFRA-9024/comment/db4968dc-6cd8-4a0e-9c91-538a1dfff343)).
""" % sum(len(r) for _,r in st.G))
for g,rows in st.G:
    w('## %s\n' % g)
    w('| Statement | Must not | Has to, and by when | A broken client | Where it stands |\n| --- | --- | --- | --- | --- |')
    for n,no,yes,q,c in rows:
        src=own.get(n) or ' '.join('"%s"' % x.replace('"',"'") .rstrip(':,')for x in q)+' Cases '+c
        w('| **%s** | %s | %s | %s | %s |' % (n,no,yes,B[n],src))
    w('')
w("""## Decided on 30 December, before version 35

[Five outcomes](dispatch://INFRA-9024/comment/40e571e6-3c91-475a-84a5-42409db564ed) on receipts, reads, the end and the removal of a topic are in the statements above, with a run and a broken client for each.

## Where the list left me a choice

I met these while a right client of my own played the runs. Each is my reading of the list, and the judge goes by it. INFRA-9025's architect has read and agreed to the first six.

| Question | My reading |
| --- | --- |
| A page from the start takes the place back while the receipt is out, or the mailbox changes meanwhile. When does the place go again? | At once or after its pause, both are right, and a saved gap may wait with it ([the sentence for rule 5](dispatch://INFRA-9025/artifact/session-mail-library-cases-md)) |
| No page can come: the connection is down, or the sign-in has no answer. Does the mail stand still? | Yes, by rule 12. The host hears of it after two minutes while the connection stands. While it is down it may hear of it or not |
| An open message stands in a mailbox that comes back. Does its number count for `reach`? | Both ways are right (LV12) |
| The save of a removal has ended a follow that heard `later`, and the host follows the topic once more | The new follow may wait the old time out or go at once (rule 7) |
| Under the mark another log is named, and a page of the read from before comes | It may end the mark once the list with the added-back topics is saved, or a later page does (rules 7 and 9) |
| A page from the start has gaps, and a copy on it still waits from before, such as one that was put off | The gaps go first, since they go before the copies of their page (rule 9). The five seconds hold that copy alone (rule 3) |
| A `list` loses its connection before its answer, or `unavailable` names a wait for it. Is that call still open when the next heartbeat comes? | Either way is right until its next try goes out. So the library may keep its old base although another log is named, or sign in at once. It may also leave a removal that the heartbeat names to the answer of that call, if the call adds the topic |
| A refusal is answered `not_here`, and the message has a second number | One answer is enough for both (NF7) |
| A dropped page alone has shown where a refused message stands in the next mailbox | Nothing holds the place once a page whose read went out later has gone over that number without it ([the sentence for rule 4](dispatch://INFRA-9025/comment/65b6eeb2-9bf6-4dd4-a834-3fbec38fc57e)) |
| A live copy names another `mailbox_id`, and no page or heartbeat has confirmed it yet. Does its number count? | Not for `reach`: a number heard of while another mailbox was present stays out of it. One read that went out after the copy is owed all the same (rule 2, LV12). The numbers that the library learned while a mailbox was the present one may count there again once it is present again |
| Does live mail go on while a sign-in is owed that no new rights asked for, such as after `no_list` or `replaces_wanted`? | Yes. Rule 2 names every condition, and this is none of them |
| A `list` is open when a heartbeat or a live copy names another log | [Both ways are right](dispatch://INFRA-9025/comment/a1444eac-1528-4781-978e-b5f77320510e). The library lets the call end, with its repeats on the old base, and takes its answer: after `no_list` that is the remembered list. Or it gives the call up for a sign-in with a null `base`, once the call has its answer or its 5 seconds are over; what the call carried stays owed. In both, no read goes until the sign-in is stored, and a `stored` of the old log settles no sign-in |
| A sign-in for `replaces_wanted` goes while an older `list` is still open | The sign-in takes that call's place (rule 13), and the older call says nothing any more: its `changed`, its refusal and its `stored` change nothing, and the host hears no word from it ([decided on 30 December](dispatch://INFRA-9024/comment/35d99220-83dd-4762-8c41-9113d73ca84f)) |
| A page comes that does not name the own mailbox in `through` | It begins no reading: what is handled stays known, the place stays, and the reading that is owed is still owed (rules 1 and 3) |
| Two servers differ: a call that names the present mailbox hears `other_mailbox` with the one before, and a read without a name brings the present one | The next call of that kind for that mailbox waits for rule 11's growing pauses, until such a call has an answer that says how it went. A page of a read without a name neither begins nor ends them. Each kind of call and each mailbox counts for itself (the sentence for version 46, LV12). Answers to calls that were out together may count once or each |
| The host refuses a message at last that came from the mailbox before | A refusal is owed once a page or a live copy in line has shown that message in the present mailbox. It goes under the number where the message was shown last: never under one that another message has now, and never under one that the present reading has not reached (rule 8, version 48) |
| A page goes over the number of a refused message and does not show it | The place may pass that number. The refusal still goes, and `not_here` ends it, or it stays out until the message comes under another number (rule 8, version 48) |
| A save strikes a change of the host after the host has named it for the whole list | The library may send that topic again, and may hold it in a save as a follow of its own (rule 7) |
| An answer names another mailbox at the moment in which a heartbeat confirms the present one | The library may go by it: its call went out after the present one was taken in (rule 2) |
| The newest try of a `list` was called malformed, and then an earlier try is answered `stored` | The next `list` may go at once or with the next regular heartbeat |
| Nothing has named a mailbox yet, and a live copy comes. Is its mailbox the present one? | No. The first page, heartbeat or answer names it, and begins no reading anew. The number of that copy counts only for its own mailbox |
| A new connection comes while the pause after `other_mailbox` runs | Its first read goes at once. It names no mailbox then, no number and no `reach`. The next read names them again, with the pause that is due. Without such a pause the first read may name them (rule 2, agreed on 30 December for version 47) |
| A live copy names a mailbox that only another live copy has named before, and no page | The present mailbox may stay or not. What is owed to it waits for the next page |
| A read has been told to wait, and meanwhile a receipt for a gap is answered. Its page names that gap again | The read was owed when the receipt was answered: the gap goes out once more, and the host isn't told again (rule 9) |
| The entry of a gap comes live a second time | It's no message, so it owes no read of its own, and no receipt waits for it. Only the `through` of a page names it (rule 4) |
| The sign-in of a recovery is `stored` while an older read is out | The library waits for that read, or gives it up and reads at once. In the second form nothing of the older page counts (agreed on 30 December for version 47) |
| The answer to a sign-in can't be read, and the host ends the session | The end waits for the answer to its repeat, within the bound: the service may have made a list |
| The service first says `unavailable` to a sign-in and then `stored` under the same request | The second answer counts for nothing, so the end needn't name that list |
| A read was answered `no_list`, no list has said so yet, and the host ends the session | The end may go at once or wait within the bound |
| A page names messages up to 41 as lost, and the service finds 41 again before the host has saved that gap | A receipt may name the place that the page gave |
| The mailbox goes back, and one number is given to two messages in turn | It belongs to the one that has it now. Nothing is left to refuse for the other |
| A live copy without an id that can be read comes while a read is out | Another read may follow: no page can say that it has shown that copy |
| A page brings a direct message in a mode that the host doesn't take | The library gives it to the host, which answers `never` unless its record has the message, also after a "not now". Only a live one is refused without a call (agreed on 30 December for version 48) |
| `list` says `stored`, `mail` says `no_list`, and the connection breaks in the pause | The list goes at once on the new connection. Only three pauses go on there: after `changed`, after a change's repeated `no_list` and after `other_mailbox` (rule 11) |
| Rights that nobody asked for change during a pause after `changed` | The first list goes at once or when the pause is over |
| A receipt confirms a gap while the known place is 0 | It may name the place or leave it out |
| The service names a wait for one refusal | It holds that refusal. The library may hold those of other messages for the same time, but the one that has waited longest goes first, so none waits for good |
| A refusal heard `bad_request`, and the mailbox gets another identity | It goes at once when a page shows the message anew, or with the next regular heartbeat |
| A receipt or a refusal heard `bad_request`, and the program stops or ends | It goes on at once, or at the bound |
| Mail that a live copy has named doesn't come for two minutes, though pages do | The host hears that the mail stands still: something else that comes is no answer for this mail (rule 12) |
| A topic is gone from a list, and the list that the host has saved already has it | The host hears it, also where the library had noted a word on that and dropped it. Two things excuse silence: a word on it that still waits for its save, and an own end, if that is the host's last word on the topic or its try without an answer can have taken the topic off this very list |
| A heartbeat takes off a topic that the library never had | The host may hear it or not |
| The rights change and come back before a connection stands | The library keeps its list, also one that `changed` brought under the same `context_id`, or states it again. If it reads without a new list, it keeps its threshold for live copies too (rule 6, version 48) |
| Copies wait or were put off while a sign-in for another log is owed | They come from memory, or by the read after that sign-in (agreed for version 48) |
| A live copy comes after `no_list` and before the recovery's read | The library gives it, or drops it, and that read brings it. A receipt or a refusal for it is right only if it was given (agreed for version 48) |
| A heartbeat names a removal and another log at once | The host hears of the removal at once, or with the answer to the sign-in, with the service's reason in both (agreed for version 48) |
| A gap that the host has saved is named again after the records went back | The library confirms it at once, or gives it again (agreed for version 48) |
| `ended` answers a `list` that carries no `end` | It counts as an answer that can't be read, so the call goes again with the pauses (rule 11, version 48) |
| The answer to a `list` with `saved` names a removal again | The library takes it in. A further `list` that goes only for `saved` waits for the growing pauses, or, for a removal that this very call had confirmed, until a heartbeat or another list names it (rule 11, version 48) |
| A refusal hears `other_mailbox`, and the library has already gone over to another mailbox and back | The next one waits for the pause, or goes at once |
| A program stops while its receipt waits for the next regular heartbeat after `bad_request` | It ends at once, or at the bound (agreed for version 48) |
| The answer refuses a topic that the host has asked for or ended once more since | The refusal comes with this answer, with the newer one, or not at all if the host ended the topic |
| A handled message is copied again, and the library may have forgotten its id | It gives the message again, and that call holds the place at the new number. Or it still knows the id, and the place passes it |
| A page from the start shows nothing and ends below the answered place | The place of the mailbox is where that page ends (rule 4) |
| A place goes again that an earlier receipt has named, because the records went back | At once, or after the first pause of a repeated receipt (rule 5) |
| A mailbox comes back in which the library had shown a copy, and the host has handled it since under another one | A receipt may name that copy's number if nothing below it is unfinished (rule 4) |
| A read is owed or out when a heartbeat names the newest number | The library may keep the time of before at which nothing was missing, until the page has come |
| A mail part comes after two minutes of "unknown", and the first page is still to come | The host may hear that the mail moves again, as long as nothing else has stood still for two minutes |
| A message below the answered place comes live | It holds the place, and one read goes: the service's records can have gone back (rule 4, version 48) |
| A sign-in is owed for another log, and it has no answer for two minutes. Does the mail stand still? | The host may hear of it or not: live mail goes on, and no read does |
| A message is put off, and then the mailbox changes. Since when does the mail stand still? | From the first "not now" or from the next one, both are right |
| A receipt was called malformed, and the host stops the program | The end need not wait for it. It may, if the next regular heartbeat comes before the bound |
| The answer to an earlier try calls a call malformed, and a later try is out | The host may hear of it, and need not |
| A list for the other number goes after rights that went and came back before a connection stood | It needs no `start`. It may count as the restatement of the rights or not, so the next one may go or stay out (rules 6 and 7) |
| An open call stands in its own mailbox at or below the answered place | It holds the place all the same: no receipt names one until the host is done with it (rule 4) |
| A whole list goes out while a topic waits in `later` | It has to name the topic if the session may have followed it before: the saved list has it, its follow is marked, or the library made that follow. A follow without the mark may be named or wait for its own call (FO17, version 48) |
| A topic is told off, comes back, and the word on that still waits for its save when a list lacks the topic again | Both words are told, or neither. The last one that the host hears is that the topic is off (rule 10, version 48) |
| An older word on a topic has its answer, and a newer one still waits | It is named as answered with its own answer, or only with the newest one's (FO14, version 48) |
| A gap comes behind the save that ends the mark, and that save waits | The mark may end with that save |
| A word comes on a message whose refusal has no answer | One read may go for it, and need not (rule 4) |
| A `list` is answered `changed` several times in a row, and only some of those calls carried a change. How long is the pause of the next one with a change? | The library may count all of these answers, or only those to calls that carried a change |
| A heartbeat says `gaps: true` in the same moment as a page answers the read before it. Then the gap is confirmed, and a restore brings it back | The host may hear of the gap once more, or the library still knows it. A second receipt names it either way (RD14) |
| A newer list has the topic again before a `list` has named it in `saved` | The removal is over (rule 10), and the word goes out no more. It could take off a removal that the library has not heard of yet |
| A receipt is answered with a lower place, again and again | It has its answer each time, so nothing stands still, and the host hears no such word |
| A whole list that was remembered has a topic whose follow still waits | Its `stored` answers no change that waits: they stay separate and go out after the sign-in (rule 7) |
| Part of a page waits for the host when `no_list` comes | It is given, or it waits until a list stands. Rule 9 drops the pages that come from then on |
| A refusal has no answer, and the first page of a new connection no longer shows its copy | The refusal goes out again under its number, and no receipt passes it before its answer (rule 4) |
| A heartbeat is answered `bad_request` | It says nothing about the mail, so no standstill begins with it |
| The host calls `close` from inside `give` | Nothing further is given, also not the next copy of the same moment |\n| When may the presence end while a call is still open after `stop`? | From 5 seconds before the bound: an answer can take that long, and the presence keeps its own share |\n| A copy comes late on the connection before. May its number count as `reach`? | It may, and need not: the number is true either way |\n| The mail stands still, and a page comes while an older receipt still waits. May the host hear that the mail moves again? | Both are right: at the page, or once all has its answer |

**Decided since, with a run each:**

| Question | The answer |
| --- | --- |
| A page has shown a finished copy, and a later page no longer does. May a receipt rest on it? | It may, and need not, while something unfinished stands behind it (version 44, rule 4) |
| The first page of a reading came from the start and began right behind a place. Must a receipt name that place? | It may, and need not: the service has it already ([the reasons](dispatch://INFRA-9025/comment/dc34aa1c-73aa-4eac-a3f6-ca02c6dda2fc)). A place that the library named in `after` still has to be named |
| A `list` is open when a heartbeat names another log. May a read go meanwhile? | Yes. Its page may be taken or dropped, and if it is dropped, one read goes after the sign-in (version 44, rule 13) |
| The program stops after the host saved that a topic was taken off, and before a `list` named it in `saved` | The host may hear of it once more after the start (rule 10) |
| The host says "not now" to a copy of the mailbox before | If the present mailbox has shown that message, the reading begins anew. If not, it holds nothing but that message (LV12) |
| The records come back older, and a page shows a refused copy again | Its refusal may go once more. The place may pass the copy either way |
| Only a dropped page or a dropped live copy has shown a message. May a receipt pass it? | No, until a page has gone over its number whose read went out after that word. One read is owed for it ([the sentence](dispatch://INFRA-9025/comment/65b6eeb2-9bf6-4dd4-a834-3fbec38fc57e)) |
| That word came from a mailbox that was not the present one, and the server is behind | One read goes, and none after its page. The next heartbeat or live copy brings the message |
| The rights change and change back before a connection stands | A `list` may go or stay out, if this program has stored the list in force under the same `context_id`. Otherwise it is due (rule 6) |
| The host has a message as 43, and the mailbox shows it as 45 | `at_host` is 45 once a page that counts, or a live copy that was taken, has shown it. A number that only a dropped page has shown may count or not |
| A page from the start ends at 2, and the next one shows 3 alone, which is open | A receipt for 2 is right, and so is none (rule 4) |
| A refused message has two numbers | One answered refusal is enough. A library that refuses the second number too is right, and its place waits for that answer (rule 5) |

## Where the judge asks for less than the list, or can't tell

Two fresh readers compared the judge with version 44. Most of what they found is repaired. This is left:

- **A handled id counts as forgotten** once no read is owed or open. A try of an earlier read that is still on its way doesn't count there.
- **Each page counts for a library with that form,** but the page of a try from an earlier read isn't heard. The rules say two things on it.
- **The two confirmation times:** while a save without a list waits, the time before and the time after both pass.
- **A standstill since the start** counts from the start. Rule 13 of the role list says so, and the list doesn't repeat it.
- **After a `changed` under other rights,** the owed sign-in may take up to 6 seconds.
- **Joined lists:** a topic that only a list in between had may be told as taken off, or not at all.

## What a library names as its own way

Where the list allows more than one way, a library says which one is its own, and the judge goes by that. In Go this is `Form`.

| Field | What it says |
| --- | --- |
| `Tries` | How the pages of one read count that went out more than once: the newest try alone, the first page ends the read, or each page counts |
| `HearsLate` | It takes the answer to a call also after its 5 seconds, until the next try goes |
| `WaitsForThePage` | It stays with its mailbox until a page names another one, also where a live copy has named it |
| `DropsForASignIn` | It drops a page that comes while a sign-in is owed for more than `replaces_wanted`, and reads once more after it |

## The faults that each call and each save gets

- **Each of the five calls, at each place where a run makes it:** the request is lost, late, or taken in twice; the answer is lost, late, unreadable, or `unavailable` with a wait; the connection breaks before the answer; the program dies before or after it.
- **`mail` and the heartbeat also get two different answers to one request, in either order.**
- **Each `save`, each gap and each answer of the host:** it waits, it fails once, it fails for a minute, or the program dies before or after it.
- **A live copy** is lost, late, or comes on the connection before.

## The events and starts that a search had missed

| What | The run |
| --- | --- |
| A page that is older than a live copy | The read goes out for `gaps`; 11 comes live and is handled; then the page comes with `through` 10 |
| A page that ends before a copy that the library knows, with neither `more` nor a wait | One replica is behind. Two copies are open from before a break, and the second is put off after that page |
| Another program's receipt | One with a higher place than this library's, and one with a lower |
| A copy of a handled message again, under a higher number | Behind a copy that was put off, while the receipt for the first is open |
| Both answers to a call that was tried twice | In either order, for each call. For `list` the first definite one ends the call ([decided on 29 December](dispatch://INFRA-9025/comment/8f4581d5-3175-479e-a36f-c336aa8f917f)) |
| A `save` that waits or fails | At each `save` of each run |
| Start: the mark `listWasAsked`, no saved list, a waiting follow with `wasFollowed` | The answer lacks that topic; it has to come as `takenOn`, once |
| Start: the service has a lower list, and no sign-in is owed | A live copy that names the lower list comes by a page. One that names the old number or a higher one goes on live ([decided on 29 December](dispatch://INFRA-9025/comment/1b8d6bac-0be5-4b59-b83c-d84a2d9d85bb)) |
| New rights while the host is asked for its whole list | The sign-in under the new rights still goes |
| Start: the first read is on its way, and no mailbox was heard yet | The mailboxes come back older; a live copy of the new one comes; then the old empty page |
| The longest wait with a random part | A named wait of 30 days: the call goes after exactly one day, so any random part on top fails |

## The form

- **As in `role-mail-runs.json`:** `world`, `scripts` with timed steps, `faults`, `statements`. Each script is played as it stands, then once for each fault at each call and each save that it makes.
- For the stores the words of [the runs of the read service](dispatch://INFRA-9025/artifact/session-service-runs-form-md): `moment`, `restore` with `store`, `to` and `identity`, `lose`, `copy`, and ids by their first appearance.
- **The host in a run:** `give` for a message, an unreadable copy and a gap, whose answer is the save; `save` for the news of the list; `wholeList`; the words that it hears. A run names what the host has saved, and no method of a library.

## What an adapter provides

A library plays the runs through an adapter of its own. The file fixes what happens and when. The model of the service, of fan-out and of the host, the clock and the judge belong to the player: Go has them in `packages/envoy/internal/sessionmailruns`, and a player in another language builds its own from the file.

**From the player to the library** (in Go the interface `Client`; each call returns at once)

| Call | Meaning |
| --- | --- |
| `Rights` | The session has other rights from now on. What the connection before still brings counts for nothing |
| `Up`, `Down` | A connection stands under the rights named last, or it broke. Each has a number |
| `Live` | A text on the live subject, with its headers and the number of its connection. It can come late, from the connection before |
| `Change` | Wishes of the agent that the host has saved, each with its id |
| `Status` | The host asks: both times of a heartbeat, and the numbers of rule 12 |
| `Stop`, `End` | The program stops, or the host ends the session. With a bound where the host names one |
| `Crash` | The process is gone |

**From the library to the player** (in Go `Outside`)

| Call | Meaning |
| --- | --- |
| `Call` | One request to the service, as bytes: `heartbeat`, `list`, `mail`, `receipt` or `refuse`, with its connection and context. The answer can come late, twice or never |
| `Give` | A message, an unreadable copy or a gap for the host. The answer is `handled`, `not now` or `never`. With it goes the count of `not now`s that the library had heard when it started the call. It may fail at once, which counts as `not now` |
| `Save` | News of the list in one write, one at a time |
| `WholeList` | The host names its topics, each saved as a change, or says that it doesn't know them |
| `Tell` | One of six words: which message was handled last, the mail stands still or moves again, changes have no answer or have one, a call is malformed |

**At a start** the library gets what the host has saved: the changes without an answer, each with its `wasFollowed`, the list with its number and topics, `listWasAsked`, whether the session is new, the project record, `path_change_saved`, and when the list was last confirmed. It gets no `list_id`.

**All time is virtual.** In Go every wait runs in a `synctest` bubble, so an adapter starts no real connection and no real timer.

**What `ask` compares** is each field of `says`, and only in the plain run: `number`, `answered`, `handled_above`, `open_for`, `came_live`, `came_by_page`, `dropped_live`, and `reads` by reason: `first page`, `higher number`, `more`, `gap`, `put off`, `again`. In Go's host interface these are `Number`, `Answered`, `HandledAbove`, `OldestOpenSince`, `CameLive`, `CameByPage`, `Reads` and `DroppedLive`.

## What the first step can't express

| It needs | Runs |
| --- | --- |
| `gap_id` | GP3, GP5, and in GP4 and GP6 the name in the receipt |
| a `gap` in the answer of `list` | FO29, FO30, FO31 and GP8; in FO5, FO20, FO26, LO11 and LO13 the runs whose answer brings a gap |
| `write` and `list_write` | LO14; in FO20, FO21 and LO15 the runs where a number stands under another write; in HB11 the run with another `list_write` |
| `came_by` in the answer of `list` | FO28; the play of FO4 whose saved list is of another stay; the second move of MV3 |
| `last_write` in `no_list` and in a whole list | FO5 and FO22, the runs with a second `no_list` and with an old whole list |
| `gaps_full` | GP2 from the full record on, HB2 and RD3 with it |
| role mail on the same connection | LV14 |
| a call that asks for a new token | the third run of FO3, where each `changed` names rights that no answer before it has named |
| a word to the host that the first list of the parent is stored | rule 6 |
| the second part: replaced sessions, a project that is taken away, `given_again` | section 6 |

All else of section 4 gets a run by hand in the first step or is a fault at a run that is there, such as the half of LO15 on the mark, HB11 with `list_read` and `gaps`, and FO20 with the number alone. The next section has that list, case by case.
""")
open('/legion/scratch/tmp/t9024/session/doc/session-mail-runs-statements.md','w').write('\n'.join(o).rstrip()+'\n\n'+open('/legion/scratch/tmp/t9024/session/doc/cases.md').read())
