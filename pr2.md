Title: feat(dispatch): an operation keeps its row's rules for repeated writes, or the server does not start (INFRA-7486)
Base: main
Branch: INFRA-10470/operation-keys

---

## Outcome

When an operation of a module takes the place of a route row, a repeat under one `Idempotency-Key` follows the same rules as before.

- An operation can now state two more of these rules, `WithholdsStoredSuccess` and `KeyedFor`, as hooks of its binding.
- The Dispatch server refuses to start when an operation would lose a rule that its row has. The refusal names the method, the address and the rule.

## Why

A module's operation replaces the row at its address. Before this change the server started with the operation also when the row had a rule for repeated writes that the operation did not have, and that rule no longer ran.

`POST /api/v2/nodes` needs `WithholdsStoredSuccess`. Six rows choose the rule for their key by the request, and need `KeyedFor`. One is `PUT /api/v2/issues/{key}/plans/{id}`: with a `previous_version` in its body it takes no key, and it runs again each time it is sent.

## Change

Each commit stands by itself:

1. **The writes of the priorities state what their kept answer names.** `POST`, `PATCH` and `DELETE` of `/api/v2/priorities` are the only writes that `app.Modules()` serves as operations. Each now states `KeptNoProject` in its policy, the value that `usecases.keptAnswers` held for it. That list keeps its line for the `PATCH`, because the row of `PATCH /api/v1/priorities/{id}` still reads it.
2. **A test of the key.** A PUT and a DELETE whose input Huma reads run once under one key.
3. **The start refuses a lost rule.** `rowRulesNotStated` in `packages/envoy/internal/dispatch/api/request_key_sight.go` goes over the rows whose address an operation takes. `LeavesOutRowsKeptAnswer` in `api/usecases/request_key_sight.go` does the same for `KeptAnswer`.
4. **`Hooks.WithholdsStoredSuccess`.** The hook gets the body of the kept success and says whether it names something that the caller cannot read now. Where it does, the server answers that the write stands, gives no part of that body, and does not run the write again.
5. **`Hooks.KeyedFor`.** The hook looks at one request and can select a `KeyedRule` for it. With `Unkeyed` the request takes no key, so the write runs each time it is sent. With `KeyedInInvocation` beside it, a step of an invocation still takes its key.

   A `KeyedRule` can say nothing else in this change. `PATCH /api/v2/issues/{key}` and `POST /api/v2/issues/{key}/check-in/reminders` choose another way to answer a repeat, not a request without a key. INFRA-10468 adds fields to `KeyedRule` for that, on this hook.

   This is not the dry run of an operation (`DryRunKey`, #22314). `DryRunKey` names one boolean of the query, and the server then treats the request as a computation that stores nothing. With `KeyedFor` the request stays a write with all its checks, and only the rule for its key changes.

6. **The start also names three rules of recovery.** They are `BeforeClaim`, `KeepsDecision` and `Resumes`.
7. **The list of routes for the docs site asks the hook too.** `envoy-dispatch route-declarations` prints `releases_refusals`, which says that a key keeps no refusal of the route. It read only the row's `WithholdsStoredSuccess`, so an operation with the hook stood there as `false`. `ReleasesRefusals` in `api/core/request_keys.go` now asks both.

What the start does with each rule of a row:

|Rule|An operation can state it|The start refuses|
|---|---|---|
|`WithholdsStoredSuccess`, `KeyedFor`|yes, as a hook|an operation that leaves it out|
|`KeptAnswer`, `Resumes`|yes, in its policy|an operation that leaves it out|
|`Recovery`, `BeforeClaim`, `Reread`, `AuthorizeBeforeRun`, `KeepsDecision`|not yet|every operation at that address, so the row stays|

`Recovery` has a field in a binding since #22313, but the server does not run it yet. So its row stays until the server does.

The two refusals, each with an example:

- `api.Register: an operation takes the place of a row that states a rule for repeated writes, and leaves that rule out: POST /api/v2/issues/{key}/risks (WithholdsStoredSuccess)`
- `api.Register: an operation takes the place of a row that states a rule for repeated writes which no operation can state, so the row must stay: POST /api/v2/definitions (Recovery)`

Two fixtures change, because the server no longer starts with them as they were:

- `TestAGoingRunReachesTheOperationsOfAModule` puts its write operation at `PUT /issues/{key}/claim`. It was at `PATCH /issues/{key}`, whose row states `KeyedFor`. The test still shows that a run reaches a write operation of a module.
- `MovedGoingRoutes` in `api/apitest/testserver/operation_rig.go` states the `KeptAnswer` of the `result-carries` row that it replaces.

## Proven by

The tests are in `packages/envoy/internal/dispatch/api/tests/routes/composition_test.go`, except the one of the priorities. The controls ran on earlier heads of this change, on commits of #21389 before its merge.

- **The priorities:** `TestEachPolicyOfAKindKeepsWhatTheKindStates` in `platform/resource/resource_test.go` holds that the writes of a kind state its `KeptAnswer` and its list does not. Without commit 1, each test that starts the real server stops at the start: `the route table holds a write that doesn't say what its kept answer names (KeptAnswer): POST /api/v2/priorities; PATCH /api/v2/priorities/{id}; DELETE /api/v2/priorities/{id}` (seen at 78b023d08077, which lacks that commit).
- **The start:** `TestAnOperationTakesARowsPlaceWithItsRulesForRepeatedWrites`, 14 cases, each with a made-up operation. Five start and nine are refused with their exact words.
  - Control at 67b3c5702961: with the checks of commit 3 taken out, each refused case of that commit fails with `the server's start refused "", want` and its refusal. The other cases pass.
  - Commit 6 has no control yet.
- **The key:** `TestAPutAndADeleteThatHumaReadsRunOnceUnderOneKey`. Control at 30d5508cbb71, where such a PUT and DELETE take no key: both cases fail with `the PUT sent again under its key ran the handler 2 times and answered 200`, and the same for the DELETE.
- **`WithholdsStoredSuccess`:** `TestAnOperationWithholdsAKeptAnswerAsARowDoes` sends seven writes to an operation and to a row with the same rule, and compares status, headers and body. Control at 24534eef2c93, where the hook reaches no layer: only the operation fails, since its rule is not asked and the kept body goes back.
- **The list of routes:** `TestTheRouteListNamesAnOperationThatReleasesItsRefusals`, for an operation with the hook and one without.
- **The first user:** INFRA-10468 ran `POST /api/v2/nodes` as an operation with `AuthorizeRequestKey` and `WithholdsStoredSuccess`, on an earlier head of this change (run `20270102T070140Z-f0ba4450ec67-068c`). It reports that all seven tests of the route and of its kept answers pass. Without the two hooks, the three tests that judge a repeat fail.
- **`KeyedFor`:** `TestAnOperationSelectsTheRequestsThatTakeNoKey`, at an address that was served before and at a new one, each with and without an invocation.
  - Control at 385db873c6e5, where the hook reaches no layer: each request that should take no key runs once instead of twice.
  - Control at a6e4060cb0c7, where the rule never holds for an invocation: only the step of an invocation that should take no key fails.

## Not proven

- Each operation in the tests of the hooks is made up. The three writes of the priorities are the only real ones, and no row that they replaced had a hook of this kind.
- The start asks only that an operation gives `KeyedFor` where its row has one. It cannot compare which requests the two select, or which rule.
- No test selects a `KeyedRule` by the query of a request. The test selects by the body.
- An error of `WithholdsStoredSuccess` goes through the server's own error writer, as at a row. No test gives back a ready `*routing.Problem` there.

## Contract change census

No route, answer, status or member changes, and no client needs a change.

- **Who can meet the refusal:** a developer of this repository who moves a route to an operation. It stops the server's start, so the tests that compose the server fail first.
- **Generated files:** none changes, since no route and no wire type changes, and no operation of `app.Modules()` has the hook yet.
- **Changelog:** no fragment, because nobody outside this repository meets the refusal.

## Order

This merges after #22047, which repairs what moved addresses lack on main.

## Verification

Checks: `dispatch results --issue INFRA-10470` at 77ef744a1c4366ce7a0031478e94b033749d3e33.

- At c7f260aa1192, commits 2 and 3 on an older main (5a2f586290bb): both vets, Gazelle, the two dead-code checks and `no_database_test` pass. The targets that need a database did not build, because two migrations of main had the same version at that commit.
- At 2356820f106fee20c3202f2e6c236a48074eaae6, commits 1 to 6 on #22047's ee77cf469ba0: both vets, Gazelle, both dead-code checks, `no_database_test`, shard 1 of `routes_test`, `second_addresses_1_test`, shard 1 of `going_test`, `routing_test`, `resource_test`, `humaserve_test`, `app_test` and `priorities_test` pass. In shard 2 of `routes_test` each test passes, and the shard is red by its time limit for one test: `TestAMemberThatItsTypeStatesIsHeldToTheBase` took 68.0 s, over the limit of 60 s. It took 51 s in an earlier run (262692dce3b2). That test came with #21389, and this change does not touch it.
- At 77ef744a1c4366ce7a0031478e94b033749d3e33, with commit 7: J3_HERE
