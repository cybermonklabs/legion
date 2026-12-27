# The negative controls of the enumeration

The enumeration in `tools/reuse/proof` compares the shipped decision against the proved rule over
every request of a stated bound. A comparison that agrees is evidence only if it could have
disagreed, so this directory holds the instrument that makes it disagree: one change to one byte
span of `tools/reuse/decide.go` or `tools/reuse/record.go`, and the whole bound walked again.

Four faults a reuse decision could carry are named as controls. Each one below is a mutant the
mutator makes over the sources as they are now, with the command that kills it. Read the mutants
with `go run ./reuse/mutate -list` from `tools`; a mutant's id is
`<file stem>:<line>:<column>:<operator>`, and its position is the first byte it changes, which for
`loop-once` is the closing brace of the loop body it cuts.

`mutate_test.go` holds every id named here to an id the mutator makes now, so a renamed line or a
moved function fails a test instead of leaving this document naming a mutant that no longer exists.

`TestTheComparisonRefusesAFaultyInstrument` in `tools/reuse/proof/enum` runs the comparison itself
with four faults of the same kind on every test run, with no mutator and no Lean: a decision that
reads only the first record, one that reads only the last, one that ignores the unit and one that
takes a different answer for the recorded one.

## Reads only the first record

`decide:144:2:loop-once` appends `break` to the end of `Decide`'s `for i := range snap.records`, so
the decision judges the first record of the store and no other. A request whose first record is
refused and whose second holds then runs the unit where the rule reuses the second record.

```
go run ./reuse/mutate -run -only decide:144:2:loop-once
```

## Reads only the last record it could reuse

`decide:142:4:return-delete` deletes the `return decision` inside that loop's `ReasonReused`
branch, so a decision that has found a record it may reuse keeps judging the records behind it and
reports the last one it could reuse, not the last record of the store. A request whose first and
second records both hold, with different results, then takes the result of the second.

```
go run ./reuse/mutate -run -only decide:142:4:return-delete
```

## Ignores which unit a record belongs to

`decide:216:2:case-delete` deletes `case !sameUnit(rec.Unit, snap.unit):` from `judge`, so a record
of another unit is judged on its completeness, its writer and its answers like a record of the unit
asked about, and is reused when they hold. A request whose only record carries a foreign unit name
then reuses it.

```
go run ./reuse/mutate -run -only decide:216:2:case-delete
```

## Reuses a record with one different answer

`decide:250:23:range-second` makes `firstDifference`'s `for _, read := range rec.Reads` read
`rec.Reads[min(1, len(rec.Reads)):]`, so the first question a record recorded is never compared
against the answer of now. A request whose record read one question, and whose world answers that
question otherwise, then reuses the record.

```
go run ./reuse/mutate -run -only decide:250:23:range-second
```
