# Controls at 764dd361 (findings; carry candidates for the next head)
- apply-base-command (BASE 49023616's command.go): infra/topology:topology_test_shard_3 fails TestTopologyApplyWaitsForALateGrant ("grant_wait_test.go:192: apply exited 1 after 0s") and TestTopologyApplyWaitsForAGrantAfterAnAdmissionWait. Detected.
- apply-bound-per-conn: shard_2 fails TestTopologyApplyAdmissionAndGrantWaitsShareOneBound ("grant_wait_test.go:257: apply exited 1 after 50s"). Detected.
- list-copied-msg: storesites_test fails TestEachNeededStoreNamesTheRepairOfItsMaker. Detected.
- list-nomaker: storesites_test fails TestEachNeededStoreHasOneMakerThatTheReleaseHolds (and ...NamesTheRepairOfItsMaker). Detected.
- list-nomode: storesites_test fails TestASiteReachedAtStartOpensOnlyAStoreOfTheReleasesStartSet, TestEachSiteNamesAKnownProcessEventAndSetting, TestEachReadIsOnAStoreTheSameProcessOpens and TestEachWriteSiteNamesItsGate. Detected.
- list-start-outside: storesites_test fails TestASiteReachedAtStartOpensOnlyAStoreOfTheReleasesStartSet. Detected.
- list-rawinfo: code_rules_vet fails with "internal/legionagents/store.go:111:15: storesites: ... (*Store).Reopen calls (*nats.Conn).Request on ENVOY_NOTIFICATIONS [INFO], which internal/storesites/sites.json does not list: add {...}", the control's own line. Detected.
- own-buckets-env: infra/buckets shard_3 fails TestBucketsCreateMakesTheCopiedBucketsWithTheVariableSet ("create_test.go:116: create with ENVOY_STREAMS_OPERATOR_MADE=1 = 1, want 0 ...; bucket is missing"). Detected.
- own-ensure-nocreate: bus_test_shard_33 fails TestAWatchersStopEndsAtTheDrop's subtests ("bound_watcher_stop_test.go:81: open the bucket: KV_envoy_watcher_stop STREAM.INFO: nats: bucket not found"), plus kv_message_reads_test.go:217 and kv_within_test.go:402. Detected: bus tests that make a bucket with the variable unset fail.
- own-keeper-off: bus_test_shard_36 fails TestTheKeeperRaisesTheBucketsItsProgramNamesBackToTheirCopies ("keeper_test.go:426: gave up waiting for each of 1 keepers to end 1 passes"). Detected.
- rows-no-mergestate: topology list names no KV_envoy_merge_state. Detected.
- apply-drop-subject: infra/topology shard_4 fails TestTopologyApplyKeepsItsLastGrantRefusalWhenAdmissionEnds ("grant_wait_test.go:208: apply exited 1 after 25s"). Detected.
- list-rawsnapshot: code_rules_vet: "cmd/listener/main.go:1125:10: storesites: ... Request with a stream-API subject whose verb the rule cannot classify: $JS.API.STREAM.SNAPSHOT.ENVOY_NOTIFICATIONS". Detected.
- r1-second-lookup: bus_test_shard_27 fails TestAnOperatorMadeHandleOpenNamesAMissingBucketsMaker (envoy_handle_gap and envoy_sessions, ensure=false/true). Detected.
- rows-presence-rollup: topology:topology_test fails TestThePresenceRowHoldsItsOwnersSpec. Detected.
- rows-no-presence: topology list names no KV_envoy_presence. Detected.
- list-stale: code_rules_vet: "storesites: internal/storesites/sites.json lists github.com/sjawhar/envoy/internal/bus purgeLegacyRoleMessages ... PurgeStream ENVOY_NOTIFICATIONS #0, and no call of ...". Detected.
- list-streaminfo: code_rules_vet: "internal/bus/stream.go:1010:15: storesites: ... migrateLegacyConsumerFilters calls ... StreamInfo on ENVOY_NOTIFICATIONS [INFO], which internal/storesites/sites.json does not list". Detected.

# c-owning attribution at 764dd361 (findings only)
- dispatch_memory_history_test is main's, not this change's: at BASE 49023616 it failed the 60 s case cap in 2 of 3 runs (76.7 s, 64.1 s; one pass at 56.5 s); at 764dd361 2 of 3 runs failed (68.4 s; 79.5 s with the test's bound ended), one passed.
- listener_group2_test_shard_4 failed once at 764dd361 and passed on its rerun and at BASE: flaky, not attributed.
- dispatch_merge_bot_runtime_test failed once at 764dd361 and passed on its rerun and twice at BASE: flaky, not attributed.
- dispatch_full_margin_memory_other_test_shard_2, dispatch_multiprocess_test and cmd/dispatch:event_store_containers_test fail at BASE too: main's.
