# Slice ownership

One `Process` keeps one liveness key and decides which of the eight slices its program works on.
`Open` draws a fresh random process id, so a restarted pod never continues an earlier claim.
The package reads and writes ownership alone: places, rows and marks are the caller's, and it creates no store.

## What the caller does

`Work.Taken` starts a slice, and nothing of the slice is read before it: the claim it carries is an answered write of the owner key.
`Claim` gives the claim that each write conditions on; the caller asks for it before each write and writes nothing where it answers false.
`Verify` compares the claim with the owner key at its leader; the caller asks for it on each new storing connection before the first write.
`Renew` gives the claim a new revision, so the caller renews here and never on the store itself.
`Drop` ends a claim that the store refuses to write under, and a later look claims the slice again with a new write.
`Work.Lost` comes once for each lost claim with its reason, and never for a slice that the caller stored and released.
`Work.Untaken` raises and ends the alarm on a slice that no process can take, and `Work.Idle` says that the program must end: see [below](#a-slice-that-stays-free).
`Release` is the clean stop, and it needs `Run` to be running; the end of `Run` alone releases nothing.
The slices that wait for their turn in it run on, so the caller keeps its connections until `Release` returns.

## Liveness, and when a process stops by itself

A process writes its key every 2 seconds, and the bucket ends a key 7 seconds after its last write.
`Open` reads that age from the bucket, so the process never assumes another one.
The process counts the key's age from the moment before it sent the last answered write, on its own clock, so the key at the server is never older than that.
At the bucket's age less one beat, 5 seconds, every claim ends with `liveness_unproven`: `Claim` answers false from that instant, even in a process that was paused and has run no timer yet.
The 2 seconds left before another process can find the key gone cover a clock difference between two servers and a write that was already sent.
When a look answers the process's own key as gone, every claim ends at once with `liveness_gone`.
An ended claim never comes back: the process beats again, and then claims a slice only with a new write on the revision it read, because another process could have found it gone in between.
For the same reason no claim begins on a write that a look sent before all claims ended, however late its answer comes: the next look writes the key again.
This age keeps two processes from working on a slice at once; a write that lands late is refused by the owner key's revision, not by this age.

The key's value names the process, and from the start of a clean stop also says `leaves`, at once and with each later beat.
A process never takes that word back, so it counts from the first look that reads it for as long as the process lives.
A value that does not decode is that of a process that stays.

## Looks

Each second a look reads the eight owner keys, then lists the liveness keys and reads each last value, all at the stream leaders.
The owner keys come first: an owner wrote its liveness key before its owner key, so a list read later shows every owner that lives.
A key that the list lacks and a delete marker mean that the process is gone.
A read that fails, or finds nothing under a listed key, says nothing: the process counts as live until a later look answers.
A look without an answered list moves no slice, and an owner key without an answer is neither free nor taken.

A process looks each quarter of a second while another one leaves, or while it holds less than its share, so a slice that was given back soon has its next owner.
Only the first slice of a stop can wait a whole second, until another process has read the word `leaves`.
A process that leaves keeps to one look a second, so that the next owner has mostly begun one slice before it gets another.

## Shares

`plan` is a pure function of one look, and every process computes it alone.
Of n processes that stay, those that hold the most have the larger shares, so a joining process moves the fewest slices.
A process that leaves has the share 0 and takes nothing, and while it holds a slice no process that stays gives one up.
Free slices are dealt out in one order, so two processes with the same look write different keys; where they looked at different moments, the owner key's revision lets one of them through.
A process above its share releases one slice, and the next only once no slice is without an owner.
A look that gives up keys without a claim gives up no claimed slice.
An owner key that names this process without a claim, left by an unanswered write or an ended claim, is written again within the share and deleted above it.

## A slice that stays free

A process that takes nothing keeps its share free for as long as it lives, since the others count it.
So a process that finds the same slice free for it at each look ends after 15 seconds (`Config.Idle`) without an answer to its tries to take it.
It ends its claims, stops its beats, deletes its liveness key and then calls `Work.Idle`, on which the program ends.
The others take its slices by the ordinary rule.

Only time between answered looks counts, and each answer to a try starts the 15 seconds again.
If the bucket refuses the tries, or the slice's owner key cannot be read, the cause is outside the process, and the next one would end for it as well.
The process then stays, and after 15 seconds `Work.Untaken` gives the cause, for an alarm.
It comes again without a cause once the slice has an owner.

## Release

A balancing release and a clean stop both store the slice's place before they delete its owner key, each on its revision.
A clean stop is the balancing release of a process whose share is 0: once the word `leaves` is stored, it gives back one slice after another, and the others run on until their turn.
It gives back at once all that it still holds in each of these cases:

- The word was not stored within one beat.
- No other process stays.
- A slice has no next owner three looks after its turn began. Its place was not stored, or nobody takes it: a process of a release that does not know the word leaves it free for the one that stops.
- Half of the time up to the deadline of `Release` is over.

It then stores all places first, so no slice waits without an owner while another one's open writes end, and deletes the liveness key last.
A place that is not stored half a look before the deadline is given up, which leaves the time to delete the keys.
A slice whose place was not stored keeps its owner key; without a liveness key that is a dead owner's, which the next look of another process takes.
A clean stop that ends early leaves its liveness key, and the others wait for its age.
