# Rows that the one queue turns red

Head `30e2bd99b19e`, base `620f9152d744`. A row goes only where its rule goes.

Rules that go:

- R1: a follow that waits for its turn is overtaken by a later unfollow or by a person's request.
- R2: a topic is left to a follow that waits and names it, and is taken out again if that follow is stopped.
- R3: a removal leaves a topic alone, or pays no debt, because a follow of it waits.
- R4: follows and unfollows wait in two queues, so the order of the turns can differ from the order of the calls.

Why: a follow no longer waits for the listener's answer to another call. It counts as soon as the change before it is saved. So in these set-ups the follow that "waited" is now carried out.

## packages/pi-envoy/extensions/harness-rows.test.ts (38 red on the head)

| Row | Rule | What happens | Why |
| --- | --- | --- | --- |
| a follow that still waits behind another one does not bring a topic back that was unfollowed after it | R1 | set up anew | The end (gone) is right. Only the follow's answer is new: it was carried out, and the unfollow ended it. |
| a person's request / a person's request of the wide form ends a topic, though a newer follow of it waits, which then ... (12 rows) | R1, R3 | replaced by rows with the end "stays", and the old end set up anew in `host-records-unsubscribe.test.ts` | The follow is newer than the request and is carried out, so the topic stays. Where the follow really waits and is stopped, the request still ends the topic: that end is right and has rows of its own on both paths. |
| the agent's unfollow of the wide form ends a topic, though a newer follow of it waits, which then ... (5 rows) | R1, R2 | replaced by rows with the end "stays" | The follow names the topic and is carried out before the unfollow of `X.>`, which leaves a topic that was asked for by its own name. |
| a topic that an unfollow of its wide form left to a follow which is stopped then ends once a second unfollow came ... | R2 | replaced, end "stays by its own name alone" | The follow that names the topic is carried out before its Stop. |
| the log names a topic left to a stopped follow only where its removal failed (2 rows) | R2 | goes | No topic is left to a stopped follow, so nothing is taken out after it, and the log line is gone. |
| where a follow and an unfollow wait for different calls: ... is stopped ... (8 rows) | R4 | set up anew in `host-records-unsubscribe.test.ts` | The ends are right: a call that is stopped before its turn changes nothing. The rows need a call that really waits, so the records are held there, on both paths. |
| where a follow and an unfollow wait for different calls: a later unfollow that has its turn first ends a follow that waits | R1, R4 | set up anew | The end (gone) is right. The warning about the overtaken follow goes. |
| a topic that an unfollow at its turn leaves to a newer follow which still waits ... (4 rows) | R2 | replaced by rows with the end "stays" | The follow is carried out and saved while the unfollow is open at the listener. |
| a fork does not take along a topic that an unfollow left to a follow which still waited | R2 | replaced by "takes along a topic that was asked for by its own name ... and not its wide form" | The follow is carried out before the fork. |
| a removal that the listener confirmed leaves no debt, though a newer follow waited then and was stopped before its turn | R3 | set up anew without the Stop | The end (no debt) is right. The newer follow stands, so the topic stays at the listener. |
| an unfollow of everything also ends a follow that still waits behind another one | R1 | set up anew | The end (gone) is right. The answers now name the topic as added and as removed. |
| a topic that is followed again while its unfollow saves goes by that follow, which waits and then is stopped | R1 | replaced, end "stays" | The follow is carried out before the Stop, and its answer says that the topic was added. |
