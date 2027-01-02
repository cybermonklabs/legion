# Plan matters from the fifth spec review of INFRA-7303's spec v27 (main 96c9a9ae)

From INFRA-7303's architect, 08:48Z, for part C's first-ask commit.

1. Owner keys carry their first ask into the timer, for example on the KeyStatement (b78df224): one start per refused lock.
2. Record a wait at a give-up or a restart; main records a wait only at a grant (Granted).
3. After a refused try or a timed-out line the registry cannot tell whether a wait in memory follows, so the turn takes over the statement's wait and observes one wait at the grant or the give-up.
4. Which locks a restarted step left out is known only once its next opening has asked, or when the step ends.
5. takeTimed changes to record waits that end without a grant.
6. Edit advisorystore/README.md:208, 221-223, 254, 256, 274 for openings.
7. Plan v37's "The batched false try has exactly one wait" stays a registry test outside an opening.
8. The client-leave query-cancel path (pool cancel on a kept connection: request_abort.go:159-186, batch.go:300-303, take_keys.go:645-647) counts as the context's end, with its own test.
9. A refused lock that goes straight to standing in line still passes through queue.wait (turn.go:414, 423-424) and counts as waited for in memory.
10. A loading write's arrival point is w.started (turn.go:335); subtract the load as turn_load.go:50-52 does.

From the fifth document review of v27 (architect, 09:01Z; none changes the spec text):

11. A stopped wait is known to be over only at the end of the write or step, since the server can ask for the lock again: keep each lock's stop time, clear it if the lock is asked again, and record the wait only at the grant or at the end; recording at the stop counts time twice when the lock comes back.
12. After the first try, a write takes the locks it already knows before its opening runs, and that step records no refusal, first ask or grant: a tree lock granted, given back, refused again and then granted shows a wait near zero, and a grant that a later busy lock undoes is never recorded. Cover that path.
13. An edit that arrives while an earlier edit of the same document is loading is refused at the document, not its owner: count that refusal as the owner lock's first ask, with its own test of two edits of one document.

From the sixth spec review of v27 (architect, 09:10Z):

14. The early take in later tries (turn.go:558, 578-602, 838-849) records no first ask and no grant today (only takeTimed does, tree_locks.go:91-109): it must keep the first ask and record at the grant (same as item 12).
15. KeepPlaceForRepeat: a write that ends without a grant while an install overtakes it keeps its place (turn.go:376-381, turn_repeat.go:22-29, 43-54); the repeat is a new write whose wait starts at its own first ask, and the first write's wait ends when it ends (a give-up). Also advisorystore/README.md:255-256 need edits beside 221-223.

From the architect, 09:17Z (spec v27 written, waiting for INFRA-7166's approval; build part C to it meanwhile, and drop the extra before the pull request opens if INFRA-7166 declines):

16. packages/envoy/loadtest/tables_help.go:485-486 defines the wait as "from the take's start to its answer"; edit it beside the advisorystore/README.md edits.
