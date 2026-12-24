# lib/dispatch-time.ts

The time reader both acceptance judges order their records by: [`prod-run-judge.ts`](../prod-run-judge.md) and [`several-merges-judge.ts`](../several-merges-judge.md).

`clock(value, what)` reads a UTC RFC 3339 time to the nanosecond since the epoch, as a `bigint`.
Dispatch writes times with up to nine fractional digits and GitHub writes whole seconds, so a step that ended later in the same millisecond as an issue's close still reads as later.
A value that is no UTC RFC 3339 time throws `Unknown`, naming `what`: a judge's answer where a record it needs is missing or unreadable, which is no verdict on the run.
Both judges answer `UNKNOWN` for it.
