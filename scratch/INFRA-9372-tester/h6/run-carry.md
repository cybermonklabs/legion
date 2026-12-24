# Run-or-carry at 47b7ba1c526e4a26b16c42e45411d666d5b8e096 (spec v39, Verification v34)

Head: 98a065de, then 2ca02e81 (merge of main 66469b7f; `git show --remerge-diff 2ca02e81` is empty, so the merge adds main's 2bb25204..66469b7f and nothing else), then 47b7ba1c (api/content_write_routes_test.go, carried from #13259: TestOnlyDeclaredRoutesWriteContent's probe of both instructed Rewrite routes).

Prior qualifying passes: c-guard and c-senders-skip at 98a065de (tester's clean run 20261224T202304Z-98a065de978f-7506 and all 62 controls failing their rows, h5/judge-all.txt); c-message-replay, c-no-route-closes and c-edge-frames at 57e7ed01 (runs ecd4 and 269a, h4/judge-all.txt), carried through 98a065de (RunCarryH5). Every mutation's anchor holds at 47b7ba1c.

Main 2bb25204..66469b7f, production Go that the checks' packages build against: api/search_bm25.go (search queries: #13493, #13495), displaymodel/issue_tree.go (the issue tree payload: #13546), cievents/serving.go (#13281), telemetry/migrate.go (#13349), testlimits/testlimits.go (comment and message text only), bus/dispatch_ci_durable.go (3 lines), mergebot/*. Test harness: internal/testnats, testpg, tests3, eventstoreimage, telemetrytest (CI #11787 and others). Test files of other tests in api, outbox, listener.

| check | decision | reason |
|---|---|---|
| c-guard | CARRY | its named tests (ownerless_comment_guard_test.go, ownerless_comment_body_test.go, ownerless_comment_probe_test.go, short-id and reference tests) and the PR code they drive (ownerless_comment_guard.go, sight.go, server.go, request_keys.go, references.go, ...) are byte-identical at 98a065de and 47b7ba1c except what main changed; main changed no file those tests or that code name; search_bm25.go and issue_tree.go serve routes the walk does not reach (search, issue tree) |
| c-senders-skip | CARRY | same: outbox and api senders tests and the relay/outbox code unchanged by main; main's outbox changes are test files of other tests |
| c-message-replay | CARRY | replay test and messages.go/broadcasts.go unchanged by main |
| c-no-route-closes | CARRY | router.go and router_test.go unchanged by main since 2bb25204; router.go imports cievents and telemetry, whose changes do not touch the no-route answer |
| c-edge-frames | CARRY | edge_frames.go and its test unchanged by main; the test imports bus, contracts and model; bus/dispatch_ci_durable.go and contracts/BUILD.bazel are not on its path |

Open question for the independent check: do main's harness changes (testnats, testpg, tests3, eventstoreimage) change how any named test runs (its database, NATS server or timing), such that a carried result could differ?
