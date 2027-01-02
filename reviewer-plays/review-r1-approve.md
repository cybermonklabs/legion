**Approved at `4307a83893795a210e542808169e4ab1544da52b`.** I have no open finding. I read this change and ran none of its tests.

## What I read
- The whole change against `main` `4cdf669fc0be`: `TakeReturn` in the store, its three callers, the registration, the tests, the guide and the changelog fragment. Beside it the store's merge of a registration (`UpsertPlanned`, `mergeForUpsert`) and the read of the known-session record.
- Applied from the base at 4cdf669fc0be: AGENTS.md, CONTRIBUTING.md, docs/testing.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md
- The base has no pull request template.
- The head differs from `c03e91aef6be` in one test of the store: its stopped row names no machine and no directory any more, since the store refuses a stopped row that does.
- Two audits at `c03e91aef6be`: one for security and correctness, one for structure. The structure audit has no structure finding. The other one named three findings that hold the merge. I followed each in the code, and none of them does. The first two are what `main` already does for every session whose row is lost, which is what was decided here. They stand under "Known limits".

## What was asked for
A session that came back from the native path once keeps its topics when its interest row is lost or damaged later: `dispatch://INFRA-9352/comment/037344eb-3121-4650-93bd-35506b767234`.

| The row | The known-session record says | Now |
|---|---|---|
| Absent, or cannot be decoded | The row had the topics of the return | Nothing is written, and the filter is held as for every other session |
| Stored without the number of the stay | The same | It gets the number alone, on the revision that was read |
| Any | It did not have them | As before |
| Any without the number | The record cannot be read | Nothing is written, and the caller gets the error |

**The registration passes over a lost row,** and it has to, since only it ends the loss. Its number reaches the store only where no row stands (`mergeForUpsert`), so it cannot replace the number of a stored row. A second return in the middle of a registration has another number, and the registration is refused as before.

## Known limits
The architect has them: `dispatch://INFRA-9352/comment/df6c0c08-bfff-4766-8df1-17781f26214d`. My list is in `dispatch://INFRA-9352/comment/00f46fae-593d-428c-b681-f43d54872d89`.
- **The known-session record is lost or unreadable as a whole, together with the row or its number:** the topics of the return come back in place of later ones, as before.
- **The interest bucket is restored to a time before the return:** the row keeps what it held then.
- **A session that gives back a controller role while its row is lost** keeps the notices of that role until its next registration. `main` holds the filter on purpose here, and has a test for the former holder.
- **A registration that leaves a topic out, over a damaged row,** narrows the filter before its own write fails. Messages of that topic can then be missed. This change leaves that order as it is.
- **A known-session record that names another session** is believed. No code writes such a record, and `main` believes it too where the row is absent.
- **The known-session record cannot be read:** the first registration or unsubscribe over such a row is refused with `503`, and the plugin tries again.

## The terms of an approval
- **Conflicts:** None with `main` `487b50db2fadd01a5aad02be86d98e7168619ee5`, joined privately by me. I read the landed #22153 in the same store package: it adds recording before roles are freed, which `TakeReturn` does not do. All callers in the joined tree use the new `TakeReturn` signature. MAIN_RECHECK
- **The runs:** RUNS_LINE
- **`ci`:** Green at this head, 436 of 436 tests, both vets and the store among them ([job](https://github.com/cybermonklabs/legion/actions/runs/53248594056/job/164900356501)).
- **The tester:** TESTER_LINE Played at `c03e91aef6be` (run `20270102T043022Z-c03e91aef6be-484c`): a session that came back, whose row is deleted or damaged, and that then leaves one topic or has its listener start. All four orders keep both other topics, and each message comes once. On `main` each of them loses at least one (run `20270102T042716Z-f414c9ea5bf7-af09`).
- **The architect** read it and has no finding: `dispatch://INFRA-9352/comment/df6c0c08-bfff-4766-8df1-17781f26214d`.

## Smaller
Read, not run. None of these holds the merge.
- **The doc of `Interest.Stay`** (`internal/store/interest.go`) says that the row took its topics over for the stay with this number. A registration over a lost row writes the number now too, with topics of its own.
- In `session_filter_held_test.go`, the helper `lose` also takes the return over again where the listener starts again. That is the act under test, so a reader looks for it in the wrong place.
- `TestASessionWhoseRowIsLostSinceItsReturnRegistersWithTopicsOfItsOwn` looks at the row's number only after the registration has confirmed its consumer, which puts the number back too. So it may stay green without the number in the registration's own write.
