# Run or carry at 2fd67368, the merge of main fd17fb18 into 0fcddb6c (#12926), Verification v50, spec v38

Tree 6f3fb169. Parents: 0fcddb6c (every before-merge check passed there) and 85e1856f, #13272's branch with main fd17fb18 merged. Main's part is 50 commits, 956c17e6..fd17fb18.
Settled by hand: packages/envoy/infra/core/accounts_test.go alone (diffs/byhand-85e1856f.diff). Every other file is main's or 0fcddb6c's text, or git's own merge of both.
Main changes no file of internal/dispatch/outbox, internal/bus, internal/dispatch/duty, natsgrant or internal/testnats. It changes files that those tests are built from (inputs-fd17.txt; the product part is diffs/main-956c-fd17-product.diff).

## Run at 2fd67368

| What | Why |
|---|---|
| c-burst: TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond (in the outbox group) | store, horizon, pgmigrate and storetest changed |
| c-stream: the ten in-process cases; the real listener of main fd17fb18, then this head's; the two 2.10.29 labels | the listener's build has changed inputs (holdrecord, natslayout, natsversion) |
| c-import: the rule and its three controls | the rule reads every Go file of the repository, and main adds some |
| c-order: all 303 named cases, with infra core, aws and gcp | changed inputs, and the conflict is in infra/core |
| c-order: main's other 345 outbox tests | the same inputs |
| c-order: the api process beside a refused worker; the seven two-process cases, three times each; main's smallest-pool test | Dispatch's build changed |
| c-order: the roll of two real builds, both directions, with control (27); main's edited roll of deliveries | main's build is a new one |
| Real programs, roles apart (drive-roles.sh) | Dispatch's start and its document shutdown changed |
| Tests where the two sides meet: 20 infra tests main added or edited, 42 api tests in the files this change edits, main's edited kill test | a clean text merge can still break them |

## Carry

| What | From | Why |
|---|---|---|
| c-burst's control (window of 1) | c3bfefb3 | no function it edits and no test it must fail changed (cmpfuncs.py) |
| c-stream's controls (1) to (3), but the 2.10.29 one, which runs | c3bfefb3 | the same |
| c-order's controls (1) to (26) and (28) to (31), and four of my own | c3bfefb3; (1) to (5) and (7) from 0fcddb6c | the same |
| The three repaired tests ten times, my planted stalls, the 60 ms gap | 0fcddb6c | outbox, bus and testnats are unchanged |
| My case of a grant withdrawn in a scan and a reconnect; the drives with one process for all roles (kill, pause, NATS restart, no ENVOY_MACHINE_ID) | c3bfefb3 | outbox, bus and duty are unchanged; the roles drive runs the changed start |
| The rendered role Deployments' ENVOY_MACHINE_ID | c3bfefb3 | main changes no Dispatch file of infra/gcp |
| The comparison of speed; one c-stream control of my own | 0f3a777d | as before |

## After the reader's challenge (List2fd6)

An independent reader found no carried result that must run. Added on its word:
- infra/core and infra/gcp: the tests that read the golden texts which hold Dispatch's reply prefix, TestEachStepRendersItsGolden among them. Both sides edit authorization-containment.golden and authorization-first-hold.golden, and my search had left testdata out.
- The comparison by function covers outbox, bus, cmd/dispatch, natsgrant and duty alone. For the changed inputs outside them the reader read the code: docs.Service.Shutdown takes its new branch only where a test sets ShutdownLeavesOwedSettlements; pgmigrate falls back to the bound it had; clocktest's SetWhen behaves as before; main changes no Dispatch file of infra/gcp.
- Left out: five tests that main added or edited behind a build tag (three of nats_callout_timeout_live_test.go, one of clusteredhub_closed_limit_live_test.go, one of clusteredhub_config_automation_test.go). They read nothing that this change edits, and CI runs them.
- The test of the conflict passes also where the render has no `timeout: 2` line, as main's text of it does; TestCalloutTimeoutIsReloadableWithoutPodRoll, in the run list, requires the line.

## 99443bc7, one commit past 2fd67368

| What | Decision | Reason |
|---|---|---|
| main's restored test of internal/dispatch/model, ten times, its package once, one planted fault | run | the only Go file the commit changes |
| all of c-burst, c-stream, c-import, c-order at 2fd67368 | carry | the commit changes that test file and THROUGHPUT.md alone; no Go file, build file or script names THROUGHPUT.md |
| infra/aws:aws_natslive_test; the five tagged tests of infra/core and infra/gcp | run | main edited them; the first renders the AWS component this change edits |
| whole-process and start drives (112 and 117 samples, NATS down at start, malformed id, rollback step) | carry, a row this list lacked | main's merge changes four functions of cmd/dispatch, all in sign-in code (WithTimeout, oidcGiveUp, oidcGiveUpClock, requestIdentityFor) |
| the speed comparison at 0f3a777d | not a carried result | no sentence of v50 asks for it; the record gives it as a past measurement at that commit |
