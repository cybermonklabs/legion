# Run-or-carry at 4095448d9b651454d85e9a25dd2ca5455c2e3eed (spec v39, Verification v34)

One commit over 47b7ba1c (no merge). Prior qualifying passes: c-guard and c-senders-skip, my runs at 98a065de, carried to 47b7ba1c (RunCarryH6); c-message-replay, c-no-route-closes and c-edge-frames, my runs at 57e7ed01, carried through 98a065de and 47b7ba1c. Every mutation still anchors at 4095448d.

Diff 47b7ba1c..4095448d (9 files): api/message_queue_publish_test.go (T7 test spells the lock statement), api/ownerless_comment_guard_test.go -> api/ownerless_comment_walk_test.go (ownerlessWalk moved; ref helpers), api/relay_message_intent.go (the package constant lockMessageAttemptSQL inlined at its one call, store.ExecLockWait(ctx, tx, `select 1 from message_deliveries where message_id = $1 and attempt = $2 for update`, messageID, attempt): same text, same call), api/release1_senders_test.go (keys through model.MessageIdempotencyKey), outbox/intents.go (comment), outbox/release1_senders_test.go (R11: the expiry observation moved after runOn), store/storetest/locks.go (doc), lint/lockwaits/lockwaits.go (the HelperSites entry reverted to main).

| check | decision | reason |
|---|---|---|
| c-guard | RUN | its named test's walk moved to a new file and its ref helpers changed |
| c-senders-skip | RUN | outbox/release1_senders_test.go (named test) changed; api/release1_senders_test.go changed; the message relay's lock statement was rewritten in place |
| c-message-replay | CARRY | its test and helpers unchanged; the message relay's statement is the same SQL text passed to the same call, so nothing the replay test can reach behaves differently |
| c-no-route-closes | CARRY | routes/ and its test unchanged; of what it imports, api changed only the inlined statement (same SQL, same call) and storetest only a comment |
| c-edge-frames | CARRY | cmd/listener and contracts unchanged; the api, outbox and storetest packages the listener tests link changed only the inlined statement and comments |
| c-guard-deployed | not this phase | after_merge |

The HTTP surface run carries: the one production change is the inlined constant (same SQL, same call).

Independent check (RunCarryH7): all three carries cannot be affected. The replay test reaches none of the changed or moved test names, and not the relay code. The old constant and the new literal have the same sha1, passed to the same call, and match main's line. storetest/locks.go and outbox/intents.go change comments only. It corrected two reasons: routes imports api and storetest, and the listener tests link api, outbox and storetest. Both reasons are reworded above.
