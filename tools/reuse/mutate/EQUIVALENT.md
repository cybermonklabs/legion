# The mutants the bound cannot tell from the original

A mutant that compiles and that the whole bound agrees with survives the enumeration. Five mutants
of the decision and eight of the harness survive it. Each carries below the argument that no
request of the bound can tell it from the original, and what would.

## The freshness limit

`decide:53:38:logic-swap` changes the second `||` of `Freshness.inside` to `&&`. The text becomes
`!f.Complete || f.Newest.IsZero() && f.Now.IsZero()`, and `&&` binds tighter than `||`, so the
mutant refuses a stored pass early when the newest full run is not complete, or when both the
newest full run and the moment of the decision are the zero time; the original refuses it when
either of the two is the zero time.

The two differ only when exactly one of them is the zero time and the full run is complete. With no
newest full run and a moment of decision that is set, the mutant takes the age of the run as the
whole time from the zero moment, which is inside the eight-day limit only for a decision made
within eight days of January 1, year 1. With a newest full run and no moment of decision, the age
is negative and `age >= 0` refuses it, as the original does.

Every decision of the bound is dated 2027-01-15, so no request can tell the two apart. A freshness
whose newest full run is the zero time and whose moment of decision is within eight days of the
zero time would kill it. That widening is not taken: an eighth freshness value grows every tier of
the bound that carries the freshness axis by about a seventh, which is not worth a mutant that
only a decision dated in year 1 can see.

## The identity of a record

`record:175:5:cond-negate` writes 0 for true and 1 for false. `record:177:3:return-delete` writes 1
and then 0 for true. Both change what `Record.identity` returns.

A decision reads an identity by equality alone: the invalidation list is keyed by the identity that
same function gave the record, a verdict names the record it judged, and `Record.Valid` holds a
record's identity against its own content with that same function. Every identity of the bound comes
from `NewRecord`, so a change to the function moves them all together, and the line the proved rule
reads carries no identity at all. Such a mutant is observable only when it gives two records of the
bound one identity, which the harness refuses, and neither does: swapping the two bytes of a boolean
is a bijection, and lengthening the encoding of true keeps the bound's records apart.

Nothing in the space of requests kills the two: only pinning one record's identity to a literal
digest would, and no test does that.

## The unit with no kind

`record:194:5:cond-false` replaces `u.Kind == ""` with `false`, and `record:195:3:return-delete`
deletes the error that branch returns. A unit with no kind is refused either way, because
`knownKind("")` is false and the branch below returns an error for it. The two branches differ in
the message they give, which no request of the bound reads: a request reads whether a record is
refused. No widening of the space of requests kills either mutant; a test that reads the message
does.

# The harness mutants the bound cannot tell from the original

`go run ./reuse/mutate -mutate-harness` mutates the harness that renders what the proved rule
sees. Each section below names what would kill its mutants, or says that nothing can.

## Branches for a request shape the bound does not build

`gate:108:6:cond-false` and `gate:109:4:return-delete` drop the nil case of `trustedBy`'s
`*reuse.TrustedWriters`, and `gate:122:51:logic-swap` drops the same case of `restoreTrust`. No
request of the bound carries a trust that is a nil `*reuse.TrustedWriters`, so no walk takes that
branch; a request that did kills all three, each reading through the nil pointer. A request with
no record carries one harmlessly, and one with a record cannot be added to the bound:
`TrustedWriters.Trusted` is a value method, so `Decide` panics as it asks whether the first
record's writer is trusted, which its comment says is the caller's error.
`TestANilPointerBehindATrustOrAnAnswersNeverGivesAReuse` holds that shape to giving no reuse.

`gate:122:59:cmp-swap-eq` needs no nil pointer. It makes `restoreTrust` put the writers back
through the slice header `trustedBy` returns rather than through the pointer the request carries,
which is the same array until a caller replaces the list. The trust a caller of the bound replaces
is one writer, so the list that replaces it is of the same length and the copy lands; a trust of
two writers that a caller replaces with one kills the mutant on its own.

`gate:124:3:return-delete` is killed by neither, and by nothing the bound could carry: after
`*held = reuse.TrustedWriters(writers)` the deleted `return` only runs
`copy(trustedBy(trust), writers)`, which copies the restored list onto itself.

## A freshness the bound does not name

`gate:82:9:bool-flip` makes `insideLimit` answer true for a freshness the bound does not name,
after it has already recorded the fault that fails the walk. Every freshness of the bound is
named, so the line is never reached; a walk that did reach it would fail on the recorded fault
whatever the answer is.

## One line rendered by a longer road

`gate:184:5:cond-false` makes `escape` take its escaping loop for every field, and
`gate:185:3:return-delete` deletes the return that hands back a field that needs no escape. The
loop writes such a field out character by character unchanged, so both render every line of the
bound as the original does. Nothing can tell either from the original: the branch they drop is
there to save work, not to decide anything.
