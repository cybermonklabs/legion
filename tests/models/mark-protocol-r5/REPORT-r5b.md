# Mark model, round 5b: the mark core's records and fan-out's copies

Model directory: `tests/models/mark-protocol-r5/` on `scratch/INFRA-8633-mark-model` (cybermonklabs/legion), module
`mark_copy.qnt`. Archive: `mark-protocol-model-r5b.tar.gz` (this report, the model directory, the evidence and
`SHA256SUMS`).

## Sources

- INFRA-7055's mark contract v3 (`dispatch doc-read --issue INFRA-7055 --artifact mark-contract-md --version 3`).
- INFRA-9512's spec v19 and its copy rules v7, which replace the copy design for every core rule; spec v19 governs where
  they differ.
- INFRA-7055's spec v88, "A marked holder (R11)", for the role service: only its claims' release enters this round.
- `r5b-differences.md` names the source line of every rule that round 5b took, changed or left out.

Round 5a (mechanism v13's booking design, removed by INFRA-6725 v30) is history: no REPORT-r5a is written, and
`mark_protocol.qnt` is not rebuilt, since what contract v3 keeps of it is what `mark_copy.qnt` models.

## Tool

Quint 0.35.0, the release binary `quint-linux-amd64` pinned in `.github/ci-tools.yaml` (sha256
97168714b661bda7383383f1104e1482d2fc5bda245ac8f49d292c17464c0b39, checked), with its Rust evaluator 0.8.0 (sha256
774020b648a887f511d040fd564a8223c62a996b80f8dc50ea24d8630235be51, checked). Every run below is bounded random
simulation or a scripted run; nothing is exhaustive. One quint process ran at a time, in the issue's pod.

## Result

No counterexample against contract v3's rows. Two open questions against INFRA-9512's spec v19 and copy rules v7, each
with a scripted run: Q1, a create's `prior` over a deposed process's live copy, which loses an older binding's
tombstone early; and Q2, a repair of `envoy_fanout` from a backup older than a repair of `envoy_session_marks`, which
brings a deleted record back, ended, against CR10. Every invariant held in every scripted run, in random simulation and
in the final focused simulation; the first focused runs found seven faults of the model, each fixed and listed below.
Every planted fault fails its run with its target property. Round 5b's earlier finding F2 (`taken.<sid>` names N
alone) was found against contract v88; contract v3 has no `taken.<sid>`, so F2 is withdrawn, and its history stands as
contract v3's case `otherBindingReturnTest`, with the control `claims-end-by-n-alone` failing it.

## What the model checks

Actors, state, the thirteen properties and the witnesses are in README.md. In short: two sessions of one partition, their
owners with one last intent each, an operator, a move back, the heads view; the two buckets and `envoy_session_ends`;
fan-out's partition owner with its restarts and takeovers, and the deposed or old process whose record puts and copy
batches can still land; the reconcile beside the core and its gate; the pending view and its fenced decision; the three
sources of case m and end (c); the role service's minimal reader; the full bucket, backups, repairs, forced recoveries
and restores.

## Scripted runs

`quint test mark_copy_test.qnt --main mark_copy_test --max-samples 1 --seed 0x51a7`: @@TESTS@@. The
deposed-owner cases: `deposedCreateAppliedTest`, `deposedCreateAfterEndTest`, `fencedEndBeatsDeposedRaiseTest`,
`noLiveHeadCaseMTest`, `notOwnerThenDeposedCreateTest`, `plainStartEndWaitsTest`, `crashRaiseBeforeRecordTest`. The
refusals and retries: `refusedRaiseRewritesCopyTest`, `crashRefusedRaiseTakeoverTest`, `endRefusedRetriedTest`,
`endThenRaiseRefusedRestartTest`, `endBOverARefusedFullTest`. The recoveries: `marksRepairRestoresRecordTest`,
`marksRepairDeletesRestoredTest`, `restoreEndsRepublishTest`, `forcedBothKeepsEndTest`,
`fanoutRepairRewritesCopiesTest`, `tombstoneFanoutAloneTest`, `lateMarkAtTombstoneTest`. The rules that round 5b
changed: `activationTermCopyTest`, `notOwnerTest`, `mEndNoHeadTest`, `moveBackCaseMTest`, `sessionEndsCaseCTest`,
`endBOverATest`, `refusedFullUnderGateTest`. One run for each fault, `otherBindingReturnTest`, and the open questions'
runs: `replayOverLiveCopyTest` and `replayOverLiveCopyTwinTest` (Q1), `fanoutRepairAfterMarksRepairTest` (Q2).

## Faults

@@FAULTS@@

## Simulation

@@SIMS@@

## Focused simulation of the deposed-owner paths

@@FOCUS@@

The first focused runs found seven violations, each a fault of the model, not of the sources; each is fixed, and the
runs named here pass:

1. `settledAgree` (start `initDeposedCreateInFlight`, seed 41): the deposed create lands before the new process's own
   create of the same mark; the new process's record put is refused, fan-out reads again and answers the mark again,
   and its copy keeps one version above the record. No rule rewrites a copy from an older record, and every later
   reconcile branch leaves the same state, so the property now asks for the same state with the copy at the record's
   version or above.
2. `endedIsTrue` (start `initDeposedRaiseInFlight`, seed 43): the ghost that records ends a record took missed an
   ended record written by a deposed flight landing (case m of a process deposed before its write landed). The ghost
   now counts it.
3. `refusedNeverStands` (start `initNoHeadInFlight`, seed 44): at a takeover the replay at P answers S's mark
   `not_owner` with no write; the old process's create then lands before the reconcile's listing, so its copy matches
   the record and the reconcile settles S with nothing. The session's stored retirement, held until S is settled, then
   ends the record with (c), as `retire`'s (m) does after a move back. The property now exempts a mark whose binding
   no live head names, and `notOwnerThenDeposedCreateTest` scripts the whole path to the (c) end.
4. `settledAgree` (start `initDeposedRaiseInFlight`, seed 43, after fix 2): the full bucket refused the record write of
   an end (b) over a recorded end (a) at one N. The model's background retry, its reconcile's forward branch and its
   quiet state knew only an end over a standing record. All three now take every end that `fanEnd` applies;
   `endBOverARefusedFullTest` scripts the retry.
5. `settledAgree` (start `initRefusedRaiseFull`, seed 46): the same gap for an end of N=2 over a record ended at N=1
   (the raise of N=2 was refused full, and the owner then ended N=2), refused full in its turn. Fixed by fix 4.
6. `settledAgree` (start `initDeposedRaiseInFlight`, seed 53): a deposed raise lands between an end's copy and its
   record write, at the version the end's copy took; the end's record write is refused, and fan-out reads again and
   applies the end again. Copy and record then carry one version, and the copy is of the later term, which wins (copy
   rules v7). The model's "end ahead" test now takes the later term at one version.
7. `tombstoneHolds` (start `initMarksRepairedTomb`, seeds 59 and 59 again): a record that fan-out deleted came back
   after a repair of `envoy_session_marks` and a repair of `envoy_fanout` from the same backup, in either order. The
   copy rules' repair of `envoy_session_marks` rests on a current copy store, and their line 101 says that a repair of
   `envoy_fanout` rolls the copies back; the model now counts the copy writes that such a second repair loses as the
   copy's, as under the whole-store restore. The second order is open question Q2 below, since the sources' CR10
   states the opposite outcome for a repair of `envoy_fanout` alone.

## Open question Q1 (for INFRA-9512)

Spec v19 line 125 names a create's `prior` as "absent where no copy stood or the whole older tombstone". At a takeover
the replay at P does not wait for the reconcile (line 135), so the new process can create over the deposed process's
live create copy of the same mark while that process's record put is still in flight. That copy is neither absent nor
a tombstone; the model takes `prior` absent. `replayOverLiveCopyTest` reaches the result: binding 1's record is
deleted and its tombstone kept; the session returns under binding 2, whose first mark's create copy holds that
tombstone as `prior`; a takeover follows; the replay creates again over the live copy with `prior` absent; the full
bucket refuses it, and the write-back removes the copy key. Binding 1's tombstone is gone before its keep ends, while
the deposed put is still in flight. Every invariant holds in the run. `replayOverLiveCopyTwinTest` goes on: the owner
hears refused and puts end (a) of that N, room frees, the deposed create lands, and binding 2's mark stands only until
that end applies (CR43's cover), so the deposed twin does no harm.

The harm: binding 1's tombstone, kept 96 hours so that a late or redelivered mark of binding 1 at or below its N is
answered ended (copy rules line 33, CR6), is gone early, and such a mark then meets no record and no tombstone. What it
gets then rests on spec v19 line 139's owner-and-binding check, which the model does not draw; the model cannot put a
late mark of binding 1 on the stream after the return (its late mark uses the current binding), so that part is not
checked. A repair of `envoy_session_marks` that brings binding 1's record back still deletes it (copy rules lines
62-68, CR19). Sources: spec v19 lines 125, 135 and 139; copy rules v7 lines 23, 29-33 and 75-80, CR6 and CR43; contract
v3 row 3 (line 17). Options: the new create's `prior` is the live copy's own `prior`; or the replay waits for the
reconcile where a live copy of an earlier term has no record.

## Open question Q2 (for INFRA-9512)

Copy rules v7 CR10: "Repair `envoy_fanout` alone from a backup taken before M5's record was deleted. Pass: ... the
record does not come back." Each store records the other's last-seen identity (copy rules line 92), and
`marks-identity` lives in `envoy_fanout`. Where a repair of `envoy_session_marks` came between the backup and the repair
of `envoy_fanout`, the restored `marks-identity` names the marks identity before that repair, so fan-out takes the
repair of `envoy_fanout` as a change of both stores, and the union writes forward the restored copy whose record is
missing. `fanoutRepairAfterMarksRepairTest` scripts it: S's mark ends (a); a backup; its end key goes and fan-out
deletes the record, leaving its tombstone; `envoy_session_marks` is repaired from the backup, and the reconcile deletes
the restored record by its tombstone and writes `marks-reconciled` (M5's case); `envoy_fanout` is then repaired from
the same backup, which holds S's copy ended (a) and no tombstone; the reconcile writes that copy forward, and the
deleted record comes back, ended (a).

The harm: the deleted, ended record holds a cap slot, and an operator's listing of `mark.*` shows it as an ended mark,
until fan-out deletes it again; its end key is gone and `EndKeyKeep` has passed, so the model's delete guard lets it go
once the gate opens (not timed). It cannot come back standing: a repair's backup is at most 24 hours old (copy rules
line 42), and fan-out deletes a record no sooner than `EndKeyKeep`, 96 hours, after its end, so the backup holds the
end; the model does not bound the age of a repair of `envoy_fanout`. Decisions while it stands: the role service
releases binding 1's claims on ended as on absent; a late mark of binding 1 at or below its N is answered ended from the
record instead of the tombstone; an owner's republished end (a) of that N is answered "ended" instead of "removed", both
saying the end took effect; a returned session's first mark under a new binding takes the record again instead of
creating one, applied either way. The one decision that changes: with the bucket at its cap, another session's mark is
refused full while this record holds the slot. Sources: copy rules v7 lines 30, 42, 60, 92 and 101, CR6 and CR10; spec
v19 line 135; contract v3 rows 3 (line 17) and 15 (line 29). Options: a repair of `envoy_fanout` writes
`marks-identity` as the current identity of `envoy_session_marks` where that store's reconcile already finished; or the
contract accepts the ended record's return as a loss of the repair.

## Open work that this round does not carry

Group C of `r5b-differences.md`, the role service of INFRA-7055's spec v88 "A marked holder (R11)" and contract v3
row 10, is owned by INFRA-9604 (task mark-model). Its inputs from this round:

- The rows (r5b-differences.md, C1 to C10, with their lines): claims under the mark (soft claim refused at every
  presence age, reap and gone test leave the role, a hard claim takes it and raises the epoch, the mark raises no epoch;
  spec v88 line 689, the decision table at line 704, contract v3 row 10 line 24); the end and today's rules at the
  first read that shows ended or absent, with presence (line 689); the fresh fence put for each decision that takes a
  role, which takes nothing at a full bucket (line 689); the answers to sends by caller kind, with the 72-hour keep
  and no extended expiry (table rows 4-7, line 689 "Role mail"); "none waits" with its order, withdrawn by a claim
  (line 689, table row 8); the held wake and the minute pass (table row 9); the cannot-read column (table, last
  column); and a new marks identity, which makes the role service read every mark again before it reaps, with no move
  (line 722).
- Row 12's candidate controls (contract v3 line 27; spec v88 line 689 "The model"): `soft-claim-takes-marked-holder`,
  `reap-takes-marked-holder`, `mark-protects-after-end`, `wake-scoped-by-other-mark`, `same-n-retry-wakes-again`, with
  its two inputs (two marks of one session with different project sets, a same-N retry that rewrites `mark.<sid>`).
- F2's history as contract v3's case: `otherBindingReturnTest` and its property `claimsKeptWhileStanding`, with the
  control `claims-end-by-n-alone`.

## Modelling choices and bounds

- Sessions S and T of one partition; suspend numbers 1 to 2 for each binding, bindings 1 to 2; a tick is 24 hours,
  the stream's age 3 ticks, `EndKeyKeep` and the tombstone keep 4 ticks, time to 10 ticks; at most 3 disruptive events
  (stops, takeovers, repairs, recoveries, a full bucket) and 6 mark messages in a trace.
- One write sequence of the partition owner at a time; the reconcile runs beside it. A forced recovery falls back to a
  lagging replica's point, a prefix of the log. A session comes back under a new binding only once its owner holds no
  intent of the old one; a new binding's suspend numbers start at 1.
- The role service is a minimal reader: claims under a binding, released on a read under a current `marks-reconciled`
  that shows that binding's mark ended, or the record absent; presence is left out. It takes each read's ended state
  into `seenEnd` only so that the N-alone control can be written.
- Left out (r5b-differences.md B13): `held.<sid>`, `markheld.<sid>`, unreadable keys, `reconcile-gen` and the fence F,
  `wake-key`, the repair's counts and `restored`, the first turn-on and the marks-off setting, the end key's raw-block
  checks, the contexts' absence rules, the wakes, more than one partition.

## The manifest entry

`manifest-entry.json` in the model directory (id `mark-copy`, owner INFRA-7053, kind quint): the thirteen hold
properties, five witnesses, the nine faults, a `ci` depth with seed 0x51a7, 300 samples of 60 steps and the fault module
`mark_copy_focus` (200 samples of 40 steps), and a `deep` depth with 20,000 samples of 80 steps and an exhaustive run
for CI to try. It was not run through the repository's manifest validator here.

## Commands and their exit statuses

@@COMMANDS@@
