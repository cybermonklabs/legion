## (a) Statements that apply a later-release predicate: the row and control that drive each

Pointers are at c6fbda69, under `packages/envoy/internal/dispatch/`. Rows and controls are row map v7's (dispatch://INFRA-9372/artifact/row-map-md, c-senders-skip). Cn is V34's control n. Each control was observed failing its row at the head or carried to it (my ledgers: h11/ledger-0e1f.tsv at 0e1fb601, scratch/INFRA-9372-tester). A probe (pNN) is a mutation I ran at c6fbda69's tree (scratch ref 7913ff23, runs 20261225T143449Z-7913ff239db8-1e9a, -a4da and -8ca0, each probe alone with the named tests at -count=1, then reversed) to see whether any row catches a predicate that no control removes.

| statement (pointer at c6fbda69) | predicate | control(s) that remove it | row that fails | status |
| --- | --- | --- | --- | --- |
| `outbox/intents.go:166-167` `earlierUnreadIntentSQL` (lane rule) | Intent | C2 | R10d (OS:411 for OS:307-308) | DRIVEN |
| `outbox/intents.go:214-218` `loadEventIntents` (publisher's intents) | Intent | C11 (keeps the copy rule), C12 (events probe) | R10c (OS:547, :553); C12's row OS:565-572 | DRIVEN for a comment.edited; the all-skipped comment.created is defect 1 (see (c)) |
| `outbox/intents.go:572-587` `loadDuePassIntents`, ordinary arm `:574` | Intent | C19 (only message kind skipped), C20 (comment arm's other-side test off), T8 (only comment intents skipped) | R10d, R17b-d, R19c-d (OS:411 for OS:310-313) | DRIVEN |
| same, past-bound arm `:581-582` | Intent | C3; C16 (sends from the past-bound arm) | R10d (OS:411 for OS:307-308); R16a (OS:493) | DRIVEN |
| `outbox/intents.go:673-681` `nextIntentPass`, intent arm | Intent | C13 | R15 (OS:234) | DRIVEN |
| `outbox/intents_adoption.go:347` `nextAdoptableAttemptSQL`, message arm | Message attempt | T5; C6 (with :197, :248) | R15 (OS:234); C6 also OS:684 | DRIVEN |
| `outbox/intents_adoption.go:335` `nextAdoptableAttemptSQL`, comment arm | Comment attempt | none | p02 fails R15: OS:234 'names … an adoption in 1s (adopting true), want neither' | DRIVEN (by R15; no V34 control: add p02 as a control) |
| `outbox/intents_adoption.go:168` `readOwedAttempts`, comment arm | Comment attempt | C4 (with :245), C5 (carried-post half), C8a (read only) | R10a-x (OS:687); R9 (OS:684); R11 (OS:427) | DRIVEN |
| `outbox/intents_adoption.go:197` `readOwedAttempts`, message arm | Message attempt | C6, C7 (with :248), C8b (read only) | R10a/R2d (OS:684); R11 (OS:427) | DRIVEN |
| `outbox/intents_adoption.go:263` `adoptAttempt`'s claim (`:245`/`:248` pick the arm) | Comment or Message attempt | C4-C7 drop it with the read; none drops the claim alone | p03b (the claim's test made always false, the read keeping its skip): the tests pass, exit 0 (run 20261225T144515Z-7913ff239db8-7ed5) | GAP |
| `outbox/intents_claims.go:39` `renewPendingIntentClaims` | Intent | C14 | R17e, R17f (OS:639, OS:683-684) | DRIVEN |
| `outbox/mentions.go:1091` `settleAbandoned`'s update | Comment attempt | none | p01 fails R10a: OS:684 'the later release's rows changed' (comment receipts 0 → 1) | DRIVEN (by R10a; no V34 control: add p01) |
| `outbox/role_expiry_notices.go:220` `keptCommentAttempts` (and its fail closure `:234`, which runs only when `:220` is false) | Post | C24; C25, C26, C29 (the carried branch of `settleKeptDelivery` `:294`) | R24 (OS:400), R25 (OS:743), R26 (OS:747) | DRIVEN |
| `store/kept_delivery_expiries.go:52` `PruneKeptDeliveryExpiries` | Post | C27 | R27 (OS:767) | DRIVEN at c6fbda69; defect 2's fix moves this predicate's text out of `model`, so C27 runs again at the next head |
| `api/delivery_sweep.go:31-32` `owedCommentAttempt` → `undeliverableDeliveries` | Comment attempt | C9 | R10e (AS:122) | DRIVEN |
| `api/delivery_sweep.go:278` `settleUndeliverableMention`'s update | Comment attempt | none | p08: the tests pass, exit 0 | GAP |
| `api/delivery_sweep.go:33-34` `supersededCommentAttempt` → `settleSupersededMentions` | Comment attempt | none | p06: the tests pass, exit 0 | GAP |
| `api/comment_delivery.go:412` `supersedeCommentDelivery`'s update | Comment attempt | none in V34 (audit Note 1 states the subtest fails without it, unobserved) | p07 fails TS/sup: AS:65 'the superseded pass settled the attempt a message intent came to name after its read' | DRIVEN (by TS/sup; no V34 control: add p07) |
| `api/post_history.go:140`, `:167` (`laterReleasePending`, read `:189`) | Comment or Message attempt | C32 | R29, R30 (AD:178, AD:115) | DRIVEN |
| `api/post_history.go:220` `queueDeletedPostSettlement` | not Comment / not Message attempt | none alone (C32 changes `:140`/`:167`) | p09 fails R29, R30: AD:41, :73, :108 (409 DELETE_CONTENDED) | DRIVEN (by R29/R30; no V34 control: add p09) |
| `api/relay_comment_intent.go:32-33` re-read after the lock; `:63` locked read | Comment attempt | C30 (re-read off), C31 (rule back in the locked read); F2/tkeyx (the send's key) | R31a (OR:132), R31b (OR:138, :142); R12 (OS:475) | DRIVEN |
| `api/relay_message_intent.go:45-46` re-read after the lock; `:60` locked read | Message attempt | none | p04 (the re-read answers false): the test passes, exit 0 | GAP |
| `api/relay_intent.go:175-180` `laterReleaseThenDone`: laterRelease answered before the done of a non-pending attempt | (the relays' answer) | none | p05 (done before laterRelease): the test passes, exit 0 | GAP |
| `model/model.go` the predicates themselves | Post `:3266`, Intent `:3292-3295`, Comment `:3302`, Message `:3309` | C1 (all off), C10 (probe as a join: plan), C12 (events probe), C18 (Intent's message arm), C20 (Intent's comment arm), C21 (Message too broad) | R10d, R21 (OS:727), C12's row, R17*, R20a (OS:418) | DRIVEN |
