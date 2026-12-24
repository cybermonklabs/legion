# Run-or-carry at 98a065de978f5f95d98ffd302940ea195e5db15e (spec v39, Verification v34)

Prior qualifying pass for every check: the tester's own runs at 57e7ed017a0dfa120d32ee8966097bf7b9694489 (clean named tests pass, build-Job runs 20261224T174310Z-57e7ed017a0d-ecd4 and 20261224T173810Z-57e7ed017a0d-269a; every V34 control fails its named row, h4/judge-all.txt; scratch/INFRA-9372-tester at 7a7b2a04). Verification is still v34. Diff 57e7ed01..98a065de: one commit, 11 files.

| check | decision | reason from the diff |
|---|---|---|
| c-guard | RUN | api/ownerless_comment_guard_test.go changed (+20/-?), one of its named tests |
| c-senders-skip | RUN | outbox tests (release1_drivers/race/seed/senders_test.go), api/release1_senders_test.go and api/post_delete_later_release_test.go (named tests) and storetest/locks.go (their lock helpers) changed |
| c-message-replay | CARRY | its test api/message_replay_release1_test.go and the code it drives (api/messages.go, broadcasts.go) unchanged; it calls none of storetest's lock helpers; outbox/intents.go changed comments only |
| c-no-route-closes | CARRY | routes/ unchanged; its test calls none of the changed helpers |
| c-edge-frames | CARRY | cmd/listener and internal/contracts unchanged |
| c-guard-deployed | not this phase | after_merge |

Other changes: internal/lint/lockwaits/lockwaits.go adds lockMessageAttemptSQL to a nogo analyzer's helper list (Bazel build only; no test reads it); outbox/intents.go changes comments only.

The real-surface HTTP run carries too: no production Go code changed (intents.go comments only).

Independent check (RunCarryH5): none of the three carries can be affected. The replay test's helpers are in unchanged files; the changed storetest lock helpers are called only from api race tests, message_queue_publish_test, cmd/dispatch, outbox and duty; routes and listener reach none of the changed code; intents.go's diff is comments only; lockwaits.go adds one HelperSites entry read only by its Analyzer (run as a code-rules vet check, not nogo).
