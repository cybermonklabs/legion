# The mutants the bound cannot tell from the original

A mutant that compiles and that the whole bound agrees with survives the enumeration. Surviving
the enumeration is not surviving every check this repository holds, so each survivor below also
ran the package's own tests over the mutated tree:
`go test -count=1 -overlay=<the mutant> ./reuse/` for a mutant of the decision, and
`go test -count=1 -overlay=<the mutant> ./reuse/proof/enum/` for a mutant of the harness, whose
`./reuse/proof/` test is the enumeration itself and adds nothing.

Eight mutants of the decision survive the enumeration, and the package's own tests kill none of
them, so each one carries the argument that no request of the bound can tell it from the original,
and, where one exists, the widening of the bound that would kill it.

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

`record:144:23:range-second` hashes a unit name from its second part. `record:175:5:cond-negate`
writes 0 for true and 1 for false. `record:177:3:return-delete` writes 1 and then 0 for true. All
three change what `Record.identity` returns.

A decision reads an identity by equality alone: the invalidation list is keyed by the identity that
same function gave the record, a verdict names the record it judged, and `Record.Valid` holds a
record's identity against its own content with that same function. Every record of the bound is
built by `NewRecord`, so a change to the function moves every identity of a request together, and
the line the proved rule reads carries no identity at all. Such a mutant is observable only when it
gives two records of the bound one identity, which the stored-form check of `enum` refuses, and
none of the three does: swapping the two bytes of a boolean is a bijection, lengthening the
encoding of true keeps the bound's records apart, and no two records of the bound differ only in
the first part of their unit name.

Two records whose unit names differ only in their first part would kill
`record:144:23:range-second`. Nothing in the space of requests kills the two mutants of
`writeBool`: only pinning one record's identity to a literal digest would, and that is a check of
the stored form of a record, not of the decision the proved rule models.

## The unit with no kind

`record:194:5:cond-false` replaces `u.Kind == ""` with `false`, and `record:195:3:return-delete`
deletes the error that branch returns. A unit with no kind is refused either way, because
`knownKind("")` is false and the branch below returns an error for it. The two branches differ in
the message they give, which no request of the bound reads: a request reads whether a record is
refused. No widening of the space of requests kills either mutant; a test that reads the message
does.

## The parts of a unit name

`record:204:47:cond-true` returns from the first turn of `Unit.Valid`'s loop over the name parts,
and `record:207:2:loop-once` breaks out of it, so both check the first part of a unit name and no
other. The bound's one unit name that is not valid UTF-8 carries the bad part first, so no request
can tell either mutant from the original. A refused record whose unit name is a valid part followed
by a part that is not valid UTF-8 would kill both.

# The harness mutants the bound cannot tell from the original

`go run ./reuse/mutate -mutate-harness` mutates the harness that renders what the proved rule
sees. Fourteen of its mutants survive, each in a branch the bound never makes the harness take.

## Records that are only ever compared with themselves

`gate:89:22:logic-swap`, `gate:89:50:logic-swap`, `gate:89:74:logic-swap`, `gate:89:92:logic-swap`,
`gate:90:24:logic-swap`, `gate:90:48:logic-swap` and `gate:90:76:logic-swap` change an `&&` of
`sameRecord` to an `||`, and `gate:52:16:logic-swap` changes the `&&` of `readable` the same way.
Every call `sameRecord` gets from the bound compares a record with itself, or with the record the
refused list holds under its identity, which is that same record; and `readable` reaches
`sameRecord` only for a record the refused list names. A conjunction of terms that all hold reads
the same as a disjunction of them.

A refused record registered under the identity of its content before one field of it was changed,
presented to a request as the changed record, would kill all eight: `readable` would then have to
tell two records of one identity apart.

## Branches for a request shape the bound does not build

`gate:107:6:cond-false` and `gate:108:4:return-delete` drop the nil case of `trustedBy`'s
`*reuse.TrustedWriters`, and `gate:119:51:logic-swap`, `gate:119:59:cmp-swap-eq` and
`gate:121:3:return-delete` do the same to `restoreTrust`. No request of the bound carries a trust
that is a nil `*reuse.TrustedWriters`, so no walk takes either branch; `restoreTrust` writes
through the slice header `trustedBy` returns instead, which holds the same array. A request whose
trust is a nil `*reuse.TrustedWriters` would kill all five.

## A freshness the bound does not name

`gate:81:9:bool-flip` makes `insideLimit` answer true for a freshness the bound does not name,
after it has already recorded the fault that fails the walk. Every freshness of the bound is
named, so the line is never reached; a walk that did reach it would fail on the recorded fault
whatever the answer is.

