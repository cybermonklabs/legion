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

No counterexample against the governing sources. Every invariant held in every scripted run, in random simulation and
in focused simulation from the deposed-owner, refusal and recovery paths; every planted fault fails its run with its
target property. Round 5b's earlier finding F2 (`taken.<sid>` names N alone) was found against contract v88; contract v3
has no `taken.<sid>`, so F2 is withdrawn, and its history stands as contract v3's case `otherBindingReturnTest`, with
the control `claims-end-by-n-alone` failing it.

## What the model checks

Actors, state, the thirteen properties and the witnesses are in README.md. In short: two sessions of one partition, their
owners with one last intent each, an operator, a move back, the heads view; the two buckets and `envoy_session_ends`;
fan-out's partition owner with its restarts and takeovers, and the deposed or old process whose record puts and copy
batches can still land; the reconcile beside the core and its gate; the pending view and its fenced decision; the three
sources of case m and end (c); the role service's minimal reader; the full bucket, backups, repairs, forced recoveries
and restores.

## Scripted runs

`quint test mark_copy_test.qnt --main mark_copy_test --max-samples 1 --seed 0x51a7`: 32 passing (exit 0). The
deposed-owner cases: `deposedCreateAppliedTest`, `deposedCreateAfterEndTest`, `fencedEndBeatsDeposedRaiseTest`,
`noLiveHeadCaseMTest`, `plainStartEndWaitsTest`, `crashRaiseBeforeRecordTest`. The refusals and retries:
`refusedRaiseRewritesCopyTest`, `crashRefusedRaiseTakeoverTest`, `endRefusedRetriedTest`,
`endThenRaiseRefusedRestartTest`. The recoveries: `marksRepairRestoresRecordTest`, `marksRepairDeletesRestoredTest`,
`restoreEndsRepublishTest`, `forcedBothKeepsEndTest`, `fanoutRepairRewritesCopiesTest`, `tombstoneFanoutAloneTest`,
`lateMarkAtTombstoneTest`. The rules that round 5b changed: `activationTermCopyTest`, `notOwnerTest`, `mEndNoHeadTest`,
`moveBackCaseMTest`, `sessionEndsCaseCTest`, `endBOverATest`, `refusedFullUnderGateTest`. One run for each fault, and
`otherBindingReturnTest`.

## Faults

@@FAULTS@@

## Simulation

@@SIMS@@

## Focused simulation of the deposed-owner paths

@@FOCUS@@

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
