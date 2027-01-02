# The shell of fan-out

`New(values, logger, clock, take).Run(ctx)` holds fan-out's connections, claims slices through `owner`, and has `take` start each one.
It answers Dispatch through `followers`, and gives the slices back when `ctx` ends.
`cmd/fanout/README.md` has the settings, the series and the stop as an operator sees them.

## Boundaries

The shell itself reads no message of the log and writes no copy, row or place.
`Service` knows a slice only as the interface `Slice`, and no other package of fan-out imports the shell.
`Copying(values)` is the `take` of the real program: it makes each slice from `internal/fanout/slice` and the old-log pass beside it.
`topology.ServersOf` says on which servers a store stands, the presences, the session records and Legion's agents included, and there is no second table.
The series of the slices come from `internal/fanout/metrics`, one `Values` for the process, and nothing here decides by them.

## The checks of a new connection

The storing connections are opened together, two to each set of servers, and end together.
They become the present ones only after each of these checks:

1. The hub's rule passes the build of each connection's server. The connection does nothing before this check. A build that the rule passes and doesn't list with `fix-numbered-old-block-get` stops nothing, but `envoy_fanout_hub_unlisted` is 1, since fan-out can be slow there when it reads old mail.
2. The server says when the login of each connection ends. It is asked once, and the life counts from before the question, so a slow answer gives no extra life.
3. The list of private projects is read at its leader (`privatelist.Reader`), which is then asked for a change every second. A list that cannot be read stops no connection, and the answers to Dispatch say so.
4. The owner key of each slice that the process holds is read through the new connections. A claim that no longer stands there ends.

The answering connection makes the first check alone, since its login can ask nothing and reaches no store.
It ends with the storing connections on which its answers rest.

A try to sign in goes once through the servers and then ends with their refusal.
The ten rounds that the bus makes by itself would keep an operator from the reason for ten seconds and more, and would all present the token that was read before the first.

`NoReconnect` is set on each connection, because one that came back by itself would have passed none of the checks.

## What goes over to the next connections

A slice runs on, and `Move` gives it the next `Stores`.
Its packages hold handles that go over the process's present connections at each call, so no reader, writer or look is made anew.
The state of a slice changes its connections on the slice's own goroutine, after the last answer that it took from the old ones.
The slice renews its claim before the next write that its owner number guards, so the server refuses a write of the old connections that lands later.
Nothing that was judged on an ended connection counts on another: not the build, the end, the private list or the answer to an open write.
So a copy is written only over the connections that its slice had when it gave the copy to the writer.
Once the slice has moved on, a copy without an answer is looked for over the next connections and not written again: a copy that stands counts, and otherwise its message is judged again.
What the old-log pass judged just before such a move is asked of it again.
The old connections stay open until their own end, so that open writes can still be answered.

When one storing connection is lost, all end at once.
The claims then stand until the liveness key could be gone for another process, so a short loss moves no slice and a long one moves them all.

## Standing still

While the next connections are refused for the build of their server, the slices copy on until 5 seconds before the present ones end.
Then `Stand` has each slice store its place with the cause `hub_refused` and the time, and neither position moves.
The note can only be written before that end, since there is no permitted connection afterwards.
A login with too short a life for 5 seconds gives half of what is left at its renewal.

## The run of a slice

A slice starts with the claim that `owner` took for the process, and `Listed` is true once its takeover has read the lists.
All slices of a process together read the records of at most 96 sessions at a time.
The process has 120 places for such reads, whatever the store, and one that waits a second for a place fails the whole takeover; the rest is for the questions around them.
After an error of its run the slice is taken over again after a second, on a renewed claim.
After `state.ErrOwnerNumberLowered` the process gives the claim up instead.
A copy goes out only while the process owns the slice of its session.
`Settle` ends the reads of the slice and waits for its open answers, and `StorePlace` stores both places in one write.
Where the rules of the place forbid that write, the older place stays, and the next owner reads more.

## Wakes

A slice wakes a session that has unread copies and runs nowhere, and `Copying` gives it what it has to know for that.

- Who runs: the presences, as `internal/fanout/notice` judges them.
- What is read: the session's record and its copied list, as `internal/fanout/records` reads them.
- Where the wake goes: the session's project in Legion's list of agents, and the list of private projects that the process holds in memory. Where that list is unread, partial or older than 60 seconds, the wake waits for its next try.

All of them go over the present connections at each call, as the slice's other handles do.

## Tests


The tests are in `cmd/fanout`, on real NATS servers, with the real slice where messages are copied, and elsewhere with one that only stores copies and its place.
Each patch in `cmd/fanout/faults` breaks one rule, and its control names the assertion that fails.
