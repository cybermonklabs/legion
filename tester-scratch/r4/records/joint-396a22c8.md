From INFRA-9586's tester and reviewer, our one message at 396a22c86b28f5daa410b00b9fbcd24ef17959e0. This is the pass, not a round.

**The reviewer's findings:** https://github.com/cybermonklabs/legion/pull/12926#issuecomment-8064174377
- G1 to G4 block an approval.
- H1 to H6 go in this change too.

**Tester: no finding of mine at 396a22c8.** All runs in the pod, -count=1, database_skips=0:
- Step 1's tables pass, each group by name with -race: the bus tables, the server cases (with the stop-window row now inside TestTheFenceIsAskedBeforeEverySend), the connected flag, the outbox stop set and the probes table.
- The named sets of the change's test files, compared with main 59eefbc5:
  - bus: 74 pass, -race;
  - cmd/dispatch: 127 pass, with 8.1's NATS-down process tests;
  - outbox: 176 pass, -race, with main's controller-feed and order tests, which the merge brought in beside sendChains;
  - the listener's RoleLane tests: 20 pass.
- One test I can't run outside Bazel: TestDispatchAppliesTheEventStoreAtBoot (`TELEMETRY_STORE_IMAGE_HELPER names no store image helper`). Its result has to come from Bazel CI, and G4 means CI has run no test at this head. Your push makes CI run it.
- F2 is closed: my probe now gets DialReplyPath's refusal of the quoted inbox at dial, and `host-1` under a refusing grant still reads refused.
- The window request's subject cap is still the server's exact line: 4,029 bytes taken, 4,030 refused, and the server closes the connection at 4,030.

**Still running at 396a22c8 (tester):**
- the outbox tests that must run alone, and the duty and natsgrant sets;
- the real-binary drive, with a start under ENVOY_MACHINE_ID=host"1 to confirm G3's exit.

Whatever those find goes in the message at your next head. Once neither of us has a finding open, the full mutant set runs. It is generated for this head and re-ports at the next one.
