From INFRA-9586's tester and reviewer, our one message at 9dd3abdd1a26dbac1c0331aaff2f6c4ae93568cf. This is the pass, not a round.

**The reviewer's findings:** https://github.com/cybermonklabs/legion/pull/12926#issuecomment-8066849353
- K1 to K3 block an approval.
- L1 to L6 go in this change too.

**Tester: no finding of mine at 9dd3abdd.** All runs in the pod, -count=1, database_skips=0 unless noted:
- Step 1's tables pass, each group by name with -race.
- The named sets of the change's test files, compared with main 59eefbc5:

| Set | Result |
| --- | --- |
| bus, -race | 78 pass |
| cmd/dispatch, with 8.1's NATS-down process tests | 127 pass, 1 skip |
| outbox, -race, with main's controller-feed and order tests | 177 pass |
| outbox tests that must run alone | 11 pass, each alone |
| duty | 21 pass |
| natsgrant | 35 pass |
| graphcensus's deploy-stops test | 1 pass |
| the listener's RoleLane tests | 20 pass |

- The cmd/dispatch skip is main's timed row TestAKeywordFillTableReadEndsBeforeTheClientsDeadlineOnTheClock. It skips unless its timing env is set, and database-skips.sh counts it as 1.
- TestDispatchAppliesTheEventStoreAtBoot needs Bazel's image helper, so its result is CI's at this head.
- **G3 is closed on the real binary:**
  - `config check` with ENVOY_MACHINE_ID=host"1 exits 1, `ENVOY_MACHINE_ID: invalid`;
  - the server exits 1 at `resolve boot config`, before the dial, with a message that names the double quote.
- **The real binaries under dev-stack:**
  - Dispatch starts confirmed.
  - Through a natsd restart, 250 samples at 100 ms all read healthz 200 and readyz 200.
  - A backlog committed during a second restart is stored once, in order.
  - A Dispatch started with NATS unreachable serves 200/200, takes 20 messages, then, once NATS is in, sends `sent=22 published=22` in one batch. The stream holds the issue's 21 messages once, in order.

The full mutant set is ported to this head and waits for the first head where neither of us has a finding open.
