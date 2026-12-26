# Mark protocol model

The model covers fan-out's mark records, their copies and tombstones, owner and operator end keys, partition restarts and takeovers, and record writes that a deposed owner already issued.
A compare-and-set conflict causes a leader re-read and another decision on the same mark; only a refusal for room writes its copy back and answers `refused: full`.
Records and copies retain each end's context snapshot and earlier ends across retries and repairs.
The role-service reader models only the decision to release a binding's claims when its mark reads ended or absent.

## Invariants

`checks.json` maps the properties and planted faults to five invariant groups.

- I1 checks that a retry of the same binding and N writes no second standing record, that a conflict is read again, that versions rise, and that a deposed copy cannot pass the owner-key fence outside the bounded restore-reuse exception.
  One map entry per session represents the single `mark.<sid>` key.
- I2 checks replayed ends, their recorded context snapshots, truthful end answers, acknowledged ends, the end-key keep, and claim release scoped by binding rather than N alone.
  Replays use the end retained in the current record and request retirement only for contexts in that snapshot.
- I3 checks that a repair of the marks bucket alone cannot resurrect a deleted record, that an acknowledged mark remains represented, and that a create over a live copy preserves the older tombstone in its `prior`.
- I4 checks that no new record stands after `retire` answers done, including an own put, a deposed put, and a mark applied while context retirement is landing.
  A common whole-store restore can reconstruct an old abandoned mark only when its backup predates that retire completion and contains no covering end evidence.
  The allowance belongs to the restored record's monotonic ghost write identity and the originating retire completion, not its binding, N, revision or version.
  Any later record write or deletion removes the allowance; an equal-value same-N overwrite is a separate planted fault.
  A copy-only backup can transfer its allowance once to the record written forward from that exact copy.
  A mark-record flight cannot land after the mark-store identity changes, because restores drop the writer's pinned connection.
- I5 checks that mail copying and takeover remain available while mark or end-store writes are pending and while the reconcile gate is closed.
  A checkpoint hold starts at the source of an actual create or raise and ends at that write's outcome or the scaled two-step batch bound.
  It also checks agreement of settled records and copies, both copy-rewrite paths, and the prohibition on forwarding a refused mark after a change of the copy store alone.

## Bounds and checks

There are two sessions in one partition, two bindings and two suspend numbers per binding.
A clock tick represents 24 hours: source retention is three ticks and end-key/tombstone retention is four.
A trace admits six mark sources, three disruptive events and ten clock ticks.

`mark_copy_test.qnt` contains the scripted histories.
`generate.py` reproduces those histories from `histories.json` and the explicit semantic cases it adds.
`focus.py <trace-directory>` converts the passing ITF states immediately before each fault's target action into pure-value focused starts.
`patches.py` reproduces the independent fault patches from `checks.json`.
A focused fault witness is true only while its own fault is selected and its target property is false; the baseline starts from the same reachable state with no fault.
The five `mark_protocol_i<n>.qnt` files each contain their baseline module, shared reachable starts, and the corresponding `mark_faults_i<n>` CI fault module.
The manifest splits typecheck, simulation and scripted checks into separate stage legs.
The baseline modules (`mark_protocol_i1` through `mark_protocol_i5`) keep `M::step` unchanged from the same fault-free reachable starts.
To reach multi-step fault counterexamples reliably within the CI simulation sample budget without adding, removing or fabricating transitions, two fault modules duplicate existing guarded `mark_copy` actions alongside `M::step` in their own `step` relation, changing only sample weights:

- `mark_faults_i3`: under `fanout-alone-tombstone-deletes`, duplicates `reconSettle("S")`, `reconSettle("T")`, `reconNextPass`, `reconFinishes`; under `repair-inside-reconcile-unexempt`, duplicates `repairFanout`, `fanStarts`, `reconSettle("S")`, `reconSettle("T")`, `reconNextPass`, `reconFinishes`; under `prior-of-live-copy-absent`, duplicates `fanMark`, `fanCopy`.
- `mark_faults_i4`: under `retire-ignores-deposed-put`, duplicates `retireAnswersDone("S")` and `flightLands(fl)` over `w.flights`.

`controls/restore-fault-removed.patch` disables the post-restore overwrite fault while leaving its CI witness required.
With that patch applied, `models run mark-protocol-i4 --depth ci --leg checks --jobs 2 --enforce-limit` must fail because no trace reaches `caught_restore_same_n_overwrite`, while the unfaulted properties still pass.

Every result is bounded simulation or a scripted history, not an exhaustive proof.
The accepted `readOwed` exception can persist until an unprocessed source ages out, at most the source's additional 72-hour retention window.

## Exclusions

The model omits held-key encodings, unreadable keys, `reconcile-gen`, the restore-wake key and wake publication, repair counters, the copy's `restored` field, turn-on and marks-off settings, raw header validation, absence-retirement timers, multiple partitions, and the full role-service admission and presence rules.
It represents context snapshots as sets of context identities with binding and registration sequence, rather than the storage stream's concrete identity/sequence encoding.
