# What has to stay when the machinery of cases goes

For INFRA-7308 (#21731), from INFRA-10470. Everything here is about **main at `72d0f63d6ce4`** (00:32Z). Each name was looked up with grep in that tree. Nothing was compiled on main. By `74367009f6eb` (00:52Z), 12 files of this list had changed, most of them in #21876, which takes `RefusalForm` out. The names that section 2 tells you to move or replace were still there. Paths are below `packages/envoy/internal/dispatch/`, unless they start with another folder.

"Case" below means one case of an address with several (`Cases`, `DryRun`, `By` of a row). The three changes that brought them are #19807 (the machinery), #21027 (the walks ask each case) and #21661 (the walk of the keyed writes).

**Do not take the three changes out with `git revert`.** On paper, with the newest first, that gives 1, 41 and 33 conflicts on main. Where it gives none, it also takes out the lines of section 1, which hold something for every route.

## 1. What stays, because it holds something for every route

### From #21027

- `api/tests/routes/route_sight_filtered_test.go`: `TestEachRouteThatAnswersARestrictedMemberSaysWhy`, with `filteredSights` and `filteredSightFaults`. Each route of `/api/v2` that answers a restricted member is in a list with its reason. Its control is inside the same test: it opens one closed route and wants exactly one fault. Runs by itself.
- the same file: `TestARowAtTwoAddressesIsListedByItsPublicOne`. A route with a public and an internal address needs one line, not two. Runs by itself.
- `api/tests/routes/no_database_tests/`: the two empty files with the names of these two tests. Without them the two tests leave the target `no_database_test`.
- `api/tests/routes/route_callers_parts_test.go`: the order of the made-up addresses in `TestAKindOfRuleKeepsItsChosenMount` (`later` is `yaks`, `stays` is `zebras`). This is a correction after #21192. In the old order the alphabet alone gives the right answer, and the test holds nothing. It judges `callerKindProblems`.
- `api/tests/routes/v2_route_folders_test.go`: `apiRoot` and `TestEachAddressBelongsToOneRoot`. This is a correction after #21192 too. An address with a name in braces in place of the version counts as a new address of `/api/v1`, so it cannot pass by the lists. Used by the tests of the route lists in this file and by `endedRouteFaults` in `api/tests/routes/api_v2_ended_test.go`.
- `CONTRIBUTING.md` at the root: the sentence on `no_database_test` ends with "to their lists". The older end names a check that #21192 removed.
- `api/tests/sight/private_project_sweep_test.go`: in `sweepKind`, the line that cuts `_test/`. It came for the made-up cases, but it also lets the sweep of private projects reach the real test hooks, such as `/api/v2/_test/artifacts/{id}/newer-content`. Used by that sweep.
- `app/absent_fields_test.go`: it takes the flag `-update` from `apitest.UpdateFixtures`. This one can go back without a loss, but there is no reason to.

### From #19807

- `platform/routing/policy.go`: `AuthorityRule.Anyone` and `AnyoneChanges`. They say of a field of a body that each caller of the route may change it. Used by the two routes below.
- `api/usecases/authorities_v2.go`: `fieldsWithoutRight`, and the rule in `authorityFaults` that wants a scope or `Anyone`. A `PATCH` that lists who may change one field has to say it of each field, or the server does not start. Used at the start of the server, for every `PATCH` with `Authorities`.
- `api/openapi.go`: the lines `if rule.Anyone { continue }`. The published document does not print such a rule.
- `api/access/route_api_v2_projects_{key}+patch.go` and `api/asks/route_api_v2_asks_{id}+patch.go`: their lines with `AnyoneChanges`.
- `api/tests/sight/authorities_v2_test.go` (`TestTheV2AuthorityGateHoldsEachDeclaredValue`) and `api/tests/rest/decode_v2_test.go` (`TestARowTheV2DecoderCannotReadRefusesToMount`): they test that rule, and the second one holds its message.

### From #21661

Nothing holds something for every route that was not there before it.

### On your first list, but from other changes

- `apptest/callerfixture/route_callers_requests.go`: `CallerRequests`. It gives the valid request for every route. It fails where a route has no request, and where a request names no route. Used by `route_callers_capture_test.go`, `route_callers_parts_test.go`, `side_by_side_generate_test.go`, `side_by_side_record_test.go` and `side_by_side_test.go` in `api/tests/routes/`. `DealCallerRequests` is that last check as a function of its own (#21661). Only a test of cases needed it apart. So the check stays, and the function can go back into `CallerRequests`.
- `api/tests/routes/second_addresses_test.go`: `TestEachSecondAddressIsComparedByOnePart` and `TestASecondAddressAnswersEachCallerAsThePublicOnePart1` to `Part6`. A route with two addresses answers each caller alike at both. Older than the cases.
- `api/tests/routes/keyed_write_walk_test.go`: `TestEveryKeyedWriteLandsOnceThroughARetry1` to `48`, `TestEachKeyedWriteIsDealtToOneNumberedTest` and `TestEveryKeyedComputationLeavesTheRowsAsTheyWere`. The 48 parts come from #16540 and the four requests for each test from #21719, which is newer than #21661. The old file brings neither #21719 nor #17374 back.
- `api/tests/rest/paged_lists_test.go`: `TestEachDeclaredListIsReadWholeByItsNextPages`, `TestANameMayOutliveItsListOnlyWhereTheRouteEnded` and `TestThePageCheckFindsAListThatRepeatsOrLosesARow`. From #20810, after #19807.

## 2. Files where one part goes and another stays

### A file goes, and a test for every route needs something in it

- `api/tests/routes/route_switch_faults_test.go` goes. `composedServer` in it stays: `TestEachRouteThatAnswersARestrictedMemberSaysWhy` calls it. Move it to `route_sight_filtered_test.go`.
- `api/tests/routes/route_callers_cases_test.go` goes. `writesOfADaemon` and `writesOnNoIssue` in it are used by the part `refused-writer-on-a-key-of-no-issue` in `routes_v2_tour_hooks_test.go`, which holds every write of a daemon. Put back the loop over `step.Missing` that stood there before #21027, or move the two.
- `api/apitest/testserver/route_switch.go` goes. `RunningInstead` in it is used by `api/apitest/testserver/results_token.go` and `api/tests/legion/legion_fence_routes_test.go`. Without cases it is `route.Handler = handler`.
- `api/route_switch_faults.go` goes. `answersAtACut` in it is used by `api/route_declarations.go`. There it is `route.Read.AsOf == routing.AsOfAnswers` again.
- `api/route_switch_policy.go` goes. `codesOf` in it is used by `api/openapi_document.go` and `api/route_policy.go`. There it is `operationCodes(mountedPolicy(route), routeFactsOf(route))` again, and the like.
- `api/core/route_cases.go` goes. `AuthForAPI` and `ScopesForAPI` in it are used by `api/core/requestkit/v2_index.go`. There they are `CallerRuleAuth(route.Caller)` and `append([]string{}, CallerRuleScopes(route.Caller)...)` again, so a route without scopes still answers an empty list.

### A file stays, and a part of it goes

| File | Goes | Stays |
|---|---|---|
| `api/tests/routes/route_sight_filtered_test.go` | the loop over `AnsweringRoutes` is a loop over the routes | all else |
| `api/tests/routes/second_addresses_test.go` | `TestEachCaseOfASecondAddressIsCompared` | the seven tests of section 1 |
| `api/tests/rest/paged_lists_test.go` | `TestEachCaseOfAnAddressIsAListOfItsOwn`, and the question `HasCases` in `listsOf` | the three tests of section 1 |
| `api/tests/routes/keyed_write_walk_test.go` | `lookedUpCase`, `serveLookedUp`, `serveBeside`, `mountOf`, and the condition `whichRequestsAreForItIsKnown`, which is then always true | `keyedShare`, `mostKeyedRequestsOfAShare`, `dealtKeyedWrites`, and the failure of `noKeyedInput` where no request is sent to a write |
| `api/tests/issues/issue_key_census_test.go` | `TestTheIssueKeyCensusReadsAWriteThatOnlyACaseServes` | all other tests |
| `api/tests/routes/id_prefix_hooks_test.go` | `TestARequestForACaseNamesNothingOfTheStepThatGivesItsCaller`, `askedOf` | all else |
| `app/modules_test.go` | `TestTheCompositionJudgesTheEntriesOfARouteWithCases`, `TestTheCompositionKnowsTheReadClassOfAnEntry` | `TestEveryRouteResolvesItsPolicy`, `TestTheCompositionRefusesARouteOfAnotherModule` |
| `api/tests/routes/refusal_cases_test.go` | `refusalsAt`, `listedForACase`, and the rows with `ofACase` | `TestEachRefusalOfAV2RouteFollowsTheCases`. Its "cases" are cases of a refusal |
| `api/apitest/testserver/as_of_equality.go` | `MadeUpAsOfRow`, and the address of a case in `ReadsAt` | the check in `ReadsAt` that each read reaches the row's own route. Before #21027 it stood in `as_of_equality_test.go` |
| `api/tests/sight/private_project_sweep_test.go` | `sweepRig` | `sweepKind`, as in section 1 |
| `api/apitest/testserver/read_only_token.go` | the `table` that `Probe` takes | `RegisterRefusalOf` and `WithRouteRegistry`: five files of tests for every route use them, most to see the server refuse a wrong route at its start |
| `api/bridge_shared_testhooks.go` | `RegistryRoutesForTest`, and the cases in `ServerRouteHandlerForTest` | `RegisterWithForTest`: `RegisterRefusalOf` calls it |
| `api/apitest/testserver/content_write_routes.go` | `ServedWithRows` in the loop, and `MadeUp` | `noteMountedWrites` and the rest, which #16407 wrote after #21027 |
| `apptest/callerfixture/route_callers_world.go` | `ServedBy`, `AtItsCase`, `Beside` | a mount that is found on another server keeps what it was given (`Whole`, `Hook`). `mount.Route = route` on the copy does that |
| `api/server.go` | `answers`, `credentialLayer`, `asOfGateOf`, the check `caseFaults` | the other checks at the start, over `routes` in place of `RoutesAndEntries(routes)` |
| `api/routes_table.go` | `pastTimesOfCases`, the loops over `AnsweringRoutes` and `RoutesAndEntries` | the sentence for `FullMembersOnly`, which is newer than #19807 |
| `api/route_policy.go` | the code that only an entry has | `DocSchemaInternal`, which is newer than #19807 |
| `api/usecases/decode_v2.go` | `NamesDryRun`, `DryRunOutsideTheQuery`, `refuseNamesForTheSwitch`, `refuseBodyForTheSwitch` | `errMalformedUpload` and its two uses |
| `api/usecases/authorities_v2.go` | `CalledAddress` | `fieldsWithoutRight`, as in section 1 |

### Names that are easy to take for a case

- `testserver.MadeUpRow` (one row, in `routes_versions.go`) stays. `MadeUp`, `MadeUpRows`, `MadeUpCases`, `MadeUpRoutes`, `MadeUpDrives` and `MadeUpAsOfRow` go.
- `api/tests/sight/access_cases_test.go` and `access_cases_world_test.go` are about who may read, not about cases of an address. In the second one only a call of `RoutesAndEntries` goes.
- `api/tests/routes/no_database_tests/`: 30 names go and the others stay. In `test_membership/keyed_writes_12/` one goes and two stay.

## 3. The counts on main

- 28 files go whole, with 7,052 lines: 5 of the server, 5 of the test kits and the composition, and 18 files of tests.
- 32 empty files that name a test go: 30 in `api/tests/routes/no_database_tests/`, one in `api/tests/issues/no_database_tests/`, one in `api/tests/routes/test_membership/keyed_writes_12/`.
- 152 files change, 7 of them `BUILD.bazel`.

The counts come from the three changes taken out on paper, and from a search for the names of the machinery. The compiler can find a few files more.

## 4. The order that we had, and why

In one pull request the order does not matter. In several, this one keeps each step able to compile.

1. **The made-up cases, and the tests of the helpers for cases.** The test server serves made-up addresses with cases, and `apptest.ReadOnlyTable` holds them. A walk that goes over plain rows again meets them, and they state no rule of their own. So they go before any walk changes.
2. **The walks in the tests of each domain** (`api/tests/` without `routes`). They call `RoutesAndEntries`, `AtPublicAddress` and `VisitsOfEntries`, and the kits with a `table`. These callers have to go before the helpers and the kits can change.
3. **The walks in `api/tests/routes` and the kits.** `CallerMountsOf` and `route_callers_cases.go` go here, when nobody in part 2 asks for them.
4. **The machinery, its checks at the start and its tests.** The fields `By`, `Cases`, `DryRun` and `Entries` go last. Each file that names one of them stops compiling then, so that is also the proof that no route has a case.

## 5. What exists of part 1

`scratch/cases-go-1` on origin, at `e09aa6ec87d9`. It is on the unmerged kit of INFRA-7486 (`f2db8b821937`), not on main. 65 files, +163 and -2,011 lines. It is **not compiled and not tested**. Use it to see how a file can look afterwards, not to merge.
