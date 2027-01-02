# Who follows a topic

`Serve` answers questions on `natsgrant.FanoutAsk` from this process's memory of its slices.
A question names one topic.
It says for whom it is asked, because an answer shows no follower that this requester may not see.
The question and the answer are generated forms, `native.FanoutQuestion` and `native.FanoutAnswer`.

## Boundaries

The package keeps no list, reads no store and matches no topic: its caller gives it a `Memory`, whose followers come from the same index that decides copies, and their topics from `route.MatchingTopics`.
It checks no login: the grants let only Dispatch publish a question, and fan-out takes its word for the requester.
It does not gather answers: the asker does, and `Missing` tells it which slices its result lacks.

## Invariants

Each owned slice gives one answer, for its own sessions alone, and names the log place that the answer stands at.
A slice asks once more whether it is owned after its answer is made, and sends nothing if it is not.
A follower is a session whose list in force at that place matches the topic.
It stands once, with each topic of its list that matches, as the list writes it: in its own spelling and with its wildcards.
A session whose list has ended or was handed over is no follower, and the answer stays whole.
A session whose list cannot be read, or is still to be found in the log, is not guessed at: the answer says that it is incomplete, and names no such session.
Nobody follows a topic in a closed lane (`mailrules.ClosedLane`), and the answer about one is whole, also while a list or the private list cannot be read.
A session that the requester may not see is no follower either, and the answer does not say that there is one.
A private list that is unreadable, unsynced or read more than 60 seconds ago hides what only it could show, and the answer says so.
A question that does not read whole is refused, by a process without a slice too.
An answer above the server's limit for a message is refused, and the asker's result then lacks that slice.
Questions are answered one after the other, and `Memory` holds a slice's lock for its lookups alone.

## Tests

`followers_live_test` asks two servers over a real NATS server with the real grant of the answering login.
`followers_latency_test` holds 21,700 lists and asks 40 questions a second for 10 seconds, and each answer has to come within half a second. A run by hand with `-followers.sample=50s` asks 2,000 questions and allows each slice one late answer.
Each patch in `faults/` breaks one invariant, and its control names the assertion that fails.
