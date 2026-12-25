# Round 5b: what the models hold against the governing sources

Sources (fetched 2026-12-25): INFRA-7055's mark contract v3 (`contract v3`, line numbers of its file: row 1 line 15 ...
row 15 line 29); INFRA-9512's spec v19 (`spec v19`); INFRA-9512's copy rules v7 (`rules v7`); INFRA-7055's spec v88,
"A marked holder (R11)" (`spec v88`: Outcomes line 689, the decision table line 704, Interfaces line 722). Each item
names the model rule, the source and its line, and the change it needs. Nothing below is changed yet.

## A. Rows that contract v3 removes

Rows 4 (line 18), 6 (line 20), 8 (line 22), 9 (line 23), 11 (line 25) and 13 (line 26) read "Removed by INFRA-6725 v30
(R18's 72-hour limit)".

1. `mark_copy`: `limit.<sid>` and its charges (`rsCharges`, `rsReceives`, `fanDropLimit`, `delRec`'s limit delete, the
   record's delete waiting for no `limit.<sid>`, `limitHasMark`, runs `limitBesideTombstoneTest` and
   `limitRemovedWithRecordTest`, fault `reconcile-leaves-limit`, witness `limitRemovedBesideTombstone`). Row 8 removed;
   spec v88 line 722: "no grant names `count`, `limit.<sid>`, `taken.<sid>`"; line 689 "Role mail": "adds no charge".
   Cut. (Fan-out's answer on v89, point 1, which this came from, falls with it.)
2. `mark_copy`: the role service's protection flag and its move (`rs.prot`, `rsMoves`, `moveKeepsProtection`). Spec v88
   line 689 "Claims under the mark": "The mark writes nothing into the lease"; line 722 "INFRA-7052's triggers": a new
   identity of the marks bucket "makes the role service read every mark again before it reaps anything, and starts no
   move". Cut; replace with C9.
3. `mark_copy`: `taken.<sid>` (already cut at ca998dfe; contract v3 row 10 line 24: "Nothing records the end for the
   role service").
4. `mark_protocol.qnt`: the whole booking design that round 5a modelled (charges in `limit.<sid>`, gate markers, owed
   closes, the purge, M4.6's move, flags and anchors, `taken.<sid>`); the count key, slots and pending entries (spec
   v19 line 133: "v33 changes it by removing row 3's `count`"); copies after P with `Nats-TTL: never` (row 4); gap
   markers and the copy deletes of ends (b) and (c) (row 6); floors (contract v3 row 3 line 17: "without its floor
   clause, which went with the floors"). History; its role-service rows are rebuilt from C below.

## B. Fan-out rules in `mark_copy` that the copy rules or spec v19 change

1. The term. Model: only a takeover raises the owner key's counter. Rules v7 line 7: "each owner-key acquisition
   raises, a takeover or a restart's activation"; line 77: "Each activation writes its owner key at one above the
   highest term it reads". Change: a plain start raises it too.
2. A copy of this activation's term. Model: a start's reconcile writes back every live copy newer than its record.
   Rules v7 lines 75-80, spec v19 line 135: it leaves as written a copy whose term is this activation's (a create or
   raise this process wrote after its activation, whose record write it owns through its pending view). Add.
3. The replay at a plain start or takeover. Model: a session's mark waits until the start's reconcile settled it (my
   assumption; variant `copy-replay-before-settle` drops it). Spec v19 line 135: "at a plain start or takeover only the
   ends and `retire`'s end (m) wait for it". Change: marks do not wait; B2 covers the copy such a mark writes.
4. A tombstone newer than its record after a new identity of `envoy_fanout` alone. Model: deletes the record. Rules v7
   line 55: "not after a new identity of `envoy_fanout` alone: there the records are current, so the reconcile rewrites
   each copy from its record, a restored tombstone among them, and deletes no record". Change.
5. The tombstone that a fanout-alone reconcile writes over a live copy. Model: the copy's case, "" for a standing copy.
   Rules v7 line 60: the copy's case where it shows the record ended, case `b` where standing; `deleted_at` the
   reconcile's time. Change to `b`.
6. A mark of an older binding. Model: answered stale. Spec v19 component 5 (line 139): a mark whose binding generation is
   above 0 and below the record's, or below an earlier end the record keeps, "takes nothing and is answered ended",
   with the case and N of that binding's newest kept end, or case `b`. Change.
7. No live head. Model: a mark is applied and then not answered. Spec v19 line 139: where fan-out holds no live head, it
   refuses `not_owner` any mark that would take the record (a first mark or a retake of an ended record), only after a
   fenced leader listing finds no live head; otherwise no answer. Add the refusal (the owner abandons on it, row 2).
8. End (b) over (a) at one N. Model: answered "ended" with no write. Rules v7 lines 239-241: "An end (b) of N on a
   record that (a) ended at N applies (b)", copy first; "An end (a) of N on a record that (b) ended at N changes
   nothing". Add.
9. Case m and case (c). Model: `headRetires` (absence) and `fanRetire` writes `m`. Contract v3 row 3 (line 17): fan-out
   writes (c) "when the session ends", and `m` "when a move back's `retire` reaches a session whose mark stands, or whose
   view is pending"; spec v19 line 131: (c) only where the selected contexts' stored heads show the session's own
   retirement; spec v88 line 689 "The end". Change: `fanRetire` writes (c) on the session's own retirement; add a move
   back's `retire` request that writes `m` (and decides a written-back pending view with `m`); absence ends no mark.
10. The no-head case of the fenced decision. Model: `fanDecide` writes `m` where no live head names the owner and
   binding. Kept by contract v3 row 3 ("retire's hook ... case m") and the copy design; rules v7 line 155 ("The
   no-head listing's fence") fences that listing. To confirm against rules v7 line 155 when changing B9.
11. Marks under the gate. Model: no decision and no answer. Spec v19 line 135: under the gate a mark is answered
   `refused: off` (Decision 3) first, `refused: full` where the bucket is full, and otherwise settled with no answer.
   Add `refused: full` under the gate; `off` stays out (no marks-on setting in the model).
12. Kept as is (same rule in the sources): the copy written first in a batch with the owner key, version only rising,
   tie by term (rules v7 lines 5-24); the refused write's write-back to `prior`, purge where absent, `pending` only for
   a reconcile's write-back (lines 18-23); tombstone keep 96 hours and its purge, `pending` tombstones replaced (lines
   25-35); the late mark answered ended at a tombstone, a new binding creates (line 34); the reconcile's branches for a
   live copy with no record and a record with no copy (lines 58-69); the settle beside `pending` keys (lines 70-74); the
   order, deletes before forward writes (line 82); the gate on `marks-reconciled` (line 105); the restore wake before
   `marks-reconciled` (line 162); an end of N ends a record at or below N, an end before its mark is held, `EndKeyKeep`
   and the record's delete time, an end retried at a full bucket (contract v3 row 3, line 17); the repair premise
   (rules v7 line 41).
13. Left out, as now, with the source of each: `held.<sid>`, `markheld.<sid>`, unreadable keys and their union of
   changes (rules v7 lines 44-51, 134-142); `reconcile-gen` and the fence F (lines 119-154; spec v19 line 135);
   `wake-key` and `first_wake_owed` (rules v7 lines 159-176); the repair's counts and the copy's `restored` field
   (lines 9, 214); before the first turn-on and the marks-off setting (line 177; spec v19 line 133); the end key's
   raw-block checks and withheld keys (spec v19 line 131); the contexts' absence rules (line 127); wakes (line 129).

## C. Role-service rules (spec v88 R11, contract v3 row 10) that the models lack

1. Claims under the mark (spec v88 line 689 "Claims under the mark", table line 704 rows 1-3; contract v3 row 10 line
   24): another session's soft claim refused at every presence age; the hand-back reap and the reaper leave the role;
   the gone test never passes; another session's hard claim takes the role and raises the epoch; the mark raises no
   epoch. `mark_copy` has only the claims' release. Add.
2. The end (spec v88 line 689 "The end"): no release at the end; once the record reads ended, or absent with the
   leader's confirmation, under a current `marks-reconciled`, today's presence, soft-claim and reap rules judge the
   holder; a resumed session keeps its claims by presence. `mark_copy`'s `rsDecides` releases at the first such read
   and leaves presence out. Add presence, or state it as left out.
3. The read behind each decision (spec v88 line 689; contract v3 row 10): a decision that takes a role (soft claim,
   reap, gone test) rests on a fence put made for it; at a full marks bucket that put is refused and the decision takes
   nothing (`unavailable`). Add the full-bucket rule.
4. Sends to a marked holder (table rows 4-7): stored and answered `stored` (sessions, Dispatch, operator); a daemon with
   `Envoy-Reads: marked` gets the 202 `marked` with `kept_until`; without it 404 `holder_lapsed`; cannot read:
   `unavailable` for the daemon with the token. Add, at least the stored answer and the 72-hour keep (C8).
5. "None waits" (line 689; table row 8): answered for the mark's N with its order only when no stored role message
   waits; a claim by the marked session withdraws it. Add.
6. The wake for a role message (line 689 "Wakes"; table row 9): one held wake on the owner's lane, re-stored, recovered
   by the minute pass. Add or state as left out.
7. Cannot read (table, last column; line 689 "Mark state that cannot be read"): each decision answers at once and
   stores nothing on an unread mark. The model's role service acts only while `marks-reconciled` is current; the fence
   refusal at a full bucket is missing (C3).
8. Role mail keeps its 72 hours from storage; the mark extends no expiry (line 689 "Role mail"). Replaces every
   protection rule of round 5a.
9. A new identity of the marks bucket: the role service reads every mark again before it reaps anything, and starts no
   move (line 722 "INFRA-7052's triggers"). Replaces `rsMoves`.
10. Row 12 (contract v3 line 27; spec v88 line 689 "The model"): INFRA-7055's one-holder model takes two marks of one
   session with different project sets and a same-N retry that rewrites `mark.<sid>`; its planted faults include
   `soft-claim-takes-marked-holder`, `reap-takes-marked-holder`, `mark-protects-after-end`,
   `wake-scoped-by-other-mark` and `same-n-retry-wakes-again`. Candidates for this model's role rows and controls.

## D. Kept

- Contract v3's case for F2's history (`otherBindingReturnTest`, `claimsKeptWhileStanding`, control
  `claims-end-by-n-alone`, which fails it at step 24).
