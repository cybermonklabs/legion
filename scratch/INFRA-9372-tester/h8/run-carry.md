# Run-or-carry at 52ecfcac97afe95568b2cdb4f31f48fab842d8a9 (spec v39, Verification v34)

One test-only commit over 4095448d (no merge): api/ownerless_comment_guard_test.go and api/ownerless_comment_walk_test.go. The guard test builds block references with refs.BlockRef, so the local blockRef is gone and the local slice that shadowed refs is now `cited`. Ten walk-only declarations move unchanged to the walk file. No production file changes. Every mutation still anchors at 52ecfcac.

Prior qualifying passes: c-guard and c-senders-skip, my runs at 4095448d's tree (scratch ref 1f952a16; clean run 20261224T225114Z-1f952a16c19e-f37d; all 62 controls, h7/judge-all.txt; tkeyx, h7 batch x2). c-message-replay, c-no-route-closes and c-edge-frames, my runs at 57e7ed01, carried through 98a065de, 47b7ba1c and 4095448d.

Runs at this head go to scratch ref e3eb4b68 = 52ecfcac + main's last .github/ci-images.yaml (from 2bb25204), so that the runner starts PostgreSQL and NATS (INFRA-9954).

| check | decision | reason |
|---|---|---|
| c-guard | RUN | both changed files are its named test's: the block references now come from refs.BlockRef |
| c-senders-skip | CARRY | its tests (api/release1_senders_test.go, api/post_delete_later_release_test.go, outbox tests) and the code they drive are unchanged; the two changed files are the guard test's, and the senders tests call none of the names they define or remove |
| c-message-replay | CARRY | its test and helpers are unchanged and call nothing in the two changed files |
| c-no-route-closes | CARRY | routes/ is unchanged; another package's test files are not compiled into routes_test |
| c-edge-frames | CARRY | cmd/listener is unchanged; api test files are not compiled into the listener tests |
| c-guard-deployed | not this phase | after_merge |

Independent check (RunCarryH8): all four carries cannot be affected. The diff touches only the two guard test files, adds no init, TestMain, package var or const, and moves the ten helpers byte for byte apart from blockRef -> refs.BlockRef and refs -> cited. The senders and replay tests use none of the 67 top-level names the two files define. routes/ and cmd/listener don't reference api test files.
