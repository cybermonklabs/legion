# Run-or-carry at 0e1fb60178f3660672e754a1bd5eda8225705f41 (spec v39, Verification v34, plan v31/v32)

One test-only commit over 52ecfcac: outbox/release1_seed_test.go, laterPostsAtSize only. It now writes the plan row's filler (comments, messages and events up to 1,000 or 16,000 rows) in one transaction, through storetest.WithoutStatementTimeout, with session_replication_role = replica, so that the filler's triggers don't run. laterPostsAtSize has one caller, the plan row at outbox/release1_senders_test.go:723.

Evidence at this head is read by Bazel label (plan v31): every shard label of api_test (48), listener_test (24) and outbox_test (2), plus routes_test, at 0e1fb601 itself, with each named test read in its shard's test.xml. The controls run with go test at scratch ref ci3 = 0e1fb601 + main's last .github/ci-images.yaml, because the runner starts no PostgreSQL at a ref without that file (INFRA-9954) and a Bazel run applies no patch.

| check | named tests by Bazel label at 0e1fb601 | controls | reason |
|---|---|---|---|
| c-guard | RUN | CARRY from 52ecfcac's tree (e3eb4b68: all 27 + k14b) | the commit touches neither the guard nor its tests |
| c-senders-skip | RUN | RUN, all 36 (V34's 32 as 34 mutations, plus t26b and tkeyx), at ci3 | the commit changes the named test's plan-row seed; control 10 (the probe as a join that scans comments) reads that row |
| c-message-replay | RUN | CARRY from 57e7ed01 | the commit touches only an outbox test file; the replay test is in api and calls nothing from outbox's test files |
| c-no-route-closes | RUN | CARRY from 57e7ed01 | routes is unchanged; outbox test files are not compiled into routes_test |
| c-edge-frames | RUN | CARRY from 57e7ed01 | cmd/listener is unchanged; outbox test files are not compiled into the listener tests |

Independent check (RunCarryH10): none of the proposed control carries can be affected. The diff is laterPostsAtSize alone, with one caller in TestTheOutboxLeavesARelease1PostAlone, already marked RUN. Only outbox_test and its parts compile the file, and the carried checks' tests are in api, routes and cmd/listener, which link only the outbox library. The three checks carried from 57e7ed01 were cleared head by head in h5-h8's run-carry lists, each checked by an independent reader. Their named tests also run by Bazel label at this head.
