1 main: the fault taken for the check's first sentence (before the cutover D1 and D2 do not start at the merges of B1 and B2).
1 target: the treatment row named //packages/daemon/internal/daemon:daemon_test_shard_16, whose build has no e2e tag and so holds no TestComposedBlockerDeliveryCutover; both rows now name the test's own target composed_blocker_delivery_cutover_test (tagged e2e).
2 existing_case: the test itself lands an intermediate-branch merge after the cutover and asserts the dependent stays held (after-intermediate-merge); it runs and passes without a patch.
