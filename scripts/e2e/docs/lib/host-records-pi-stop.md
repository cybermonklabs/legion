# lib/host-records-pi-stop.ts

`stopTellsTheTruth(scenarios, dir)` checks Stop through real Oh My Pi, scratch Dispatch and the relay in the [relay proof](../host-records-relay.md).
It is local-only and not selected by the [pod proof](../host-records-pod-kind.md), which runs the [Stop that leaves Envoy's mail](host-records-pi-envoy-only-stop.md).

Early cases stop a busy turn before the person's message is handed over and while it waits in omp's queue.
The hold before the hand-over names the person's message as soon as its frame is seen, because a post on the followed issue can come first and would otherwise be held in its place.
The answer must withdraw exactly that person's message, with a durable withdrawn record and no later execution of the same attempt.
Session mail, issue-comment mail and mail sent after Stop must still show once.
A fresh Retry of an unseen withdrawn message must show.
A further case keeps the records unreadable while the host holds a person's message.
The Stop's answer must not name it, and Dispatch must say that its outcome is not known while the records are still down.
Once they can be read, the record is `stop-not-known`, the same attempt never runs, and a Retry shows.

The late case uses a SQL journal and locks its row while omp takes a queued message.
The scripted model holds its reply to that message, so the turn still runs when the Stop comes.
While the lock holds, the frame must stay unanswered.
The Stop must answer `stopped`; an answer that there was nothing to stop fails.
After releasing the lock the case compares that answer, completion, Dispatch answer and conversation.
`late-stop.json` records whether the outcome was conversation, withdrawn or stop-not-known; the schedule does not require every run to reach stop-not-known.
A stop-not-known result must have Dispatch's not-known answer, and no outcome may change its row count after restart and a same-attempt repeat.
Every turn watcher and database lock has a matching release path.
