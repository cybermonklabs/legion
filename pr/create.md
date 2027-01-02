**Outcome:** an operation that Huma reads can make an issue, because the create returns the issue or an error and no longer writes its own answer. No caller sees a difference.

**Why:** the create of an issue took the `http.ResponseWriter` and wrote every answer itself. So `POST /api/v2/issues` and the project's outage call could not move onto Huma without a copy of it. INFRA-7486 moves these calls; `POST …/outages` and `POST /api/v2/issues` both need this change first.

**Change:**

- `issuekit.CreateIssue(ctx, writer, input, outage)` takes a context and the request's writer, and returns the created issue or an error.
- `POST /api/v1/issues` and `POST /api/v2/issues` share `AnswerIssueCreate`, which writes the answer.
- The outage call writes its own answer. When another join made the outage's issue first, the create returns `ErrOutageIssueExists`, and the call joins that issue.
- No answer, row or event changes.

**Proven by:** the cluster run `create1` at `4330ab2c11996007e820329cc6a84e34d395627f`: `go build ./...`, `go vet -tags testhooks`, and 313 of 313 tests of the targets listed under Verification. The run rendered the documents again and ran Gazelle, and neither changed a file.

**Not proven:** the run built on `main` at `957c6b742b`. Main has moved since; the branch merges without a conflict, and the merge itself is not built here.

## What the tests prove for both callers

The tests are under `packages/envoy/internal/dispatch/api/tests/`. All of them passed in the run.

| Answer | Test |
|---|---|
| A near copy is refused | `issues/duplicates_test.go` `TestCreateIssueDuplicateRefusesANearCopyOfAnOpenIssue`; `writes/refusal_bytes_test.go`, rows `v1/issue-duplicate` and `v2/issue-duplicate`, compare the bytes at both addresses |
| The same refusal sent again under its key | `issues/issue_answer_replay_test.go` `TestARepeatedDuplicateRefusalMatchesANewRequest` |
| A new issue, and the same key sent again, at both addresses, while a schema install makes the create run a second time | `requests/keyed_create_schema_install_test.go` `TestAKeyedCreateThatASchemaInstallOvertakesStoresOnceAndKeepsOneAnswer` |
| A reference that an issue already holds | `requests/server_test.go` `TestExternalIssueResolutionAndAutoCreation`; `issues/issues_test.go` `TestCreateExternalIssueIsIdempotentDuringConcurrentCreation`; `search/related_check_test.go` `TestCreateExistingExternalIssueAnswersNoCheckWasMade`; `plain/write_advice_test.go` `TestWriteAdviceOnIdempotentExternalIssueCreate` |
| An issue with its opening pull request, and two creates of one GitHub reference | `rest/opening_pull_request_test.go` `TestIssueWorkflowKeepsTheOpeningPullRequest`, `TestConcurrentIssueCreatesResolveBothGitHubReferenceSpellings` |
| An outage: opened, joined, closed, and its lost answer recovered | `legion/legion_outage_test.go` `TestLegionOutageOpensCommentsAndClosesOnce`, `TestLegionOutageRecoversALostAnswer` |
| An outage: the second of two joins finds the issue that the first made | `legion/legion_outage_test.go` `TestTwoJoinsOfOneNewOutageOpenOneIssue` (new) |

## Where an answer could differ

Read these places first:

1. **The answer is written after the function's deferred steps.** The rollback, the discard of the ledger and the end of the embedding now run before the answer, not after it.
2. **An error is written with the route's own request.** Before, its context also carried the caller of the pointer checks. Only `docs/block_pointer_checks.go` reads that value, and no error writer does.
3. **The outage resolves the daemon's writer before the create.** A failure there is answered by the outage call itself.
4. **The second join of an outage runs after the first create has returned,** and no longer inside it. The new test holds both joins at the project's lock to reach this path.

## Contract change census

No route, field, code or status changes, so no reader outside the server changes. Inside it, `git grep -n "issuekit.*CreateIssue(\|issuekit.*AnswerIssueCreate("` over `packages/envoy` at the head finds three callers of the create: `api/issues/issue_create.go`, `api/issues/v2_issues.go` and `api/legion/legion_outage.go`. All three are changed here. The old name `CreateIssueFrom` is gone from the code.

Two open pull requests change small parts of `issuekit/issue_create.go`: #22164 and #17696.

## Verification

On the build cluster at `4330ab2c11996007e820329cc6a84e34d395627f` (Job `legion-rt-mvplr`):

```
go build ./...                                                                      (packages/envoy)  ok
go vet -tags testhooks ./internal/dispatch/api/... ./internal/dispatch/app/... ./cmd/...              ok
bazel run //:gazelle                                                                                  no file changed
bazel test //packages/envoy/internal/dispatch/api/tests/{issues,issuelists,requests,legion,rest,routes,search,writes,going,dependencies,plain}:all
           //packages/envoy/internal/dispatch/upkeep:all //packages/envoy/internal/dispatch/api:all
           //packages/envoy/internal/dispatch/api/{core,issues,search}/... //packages/envoy/checks/...
           //packages/envoy/internal/dispatch/model:all
           //packages/envoy/cmd/dispatch:openapi_check //packages/envoy/cmd/dispatch:openapi_hooks_check //:gazelle_test
Executed 313 out of 313 tests: 313 tests pass.
```

`Larger package tests / ci`, which is not a required check, is red at this head. Five shards reached their 300 seconds on that runner, and each failure is a wait that gave up before that limit. In the run above the four shards of `issues`, `legion` and `routes` pass, each in less than 150 seconds: `issues_test_shard_1` and `_2`, `legion_test_shard_2`, `routes_test_shard_1`. The fifth, `closes_test_shard_1`, is not in that run.

Checks: `dispatch results --issue INFRA-7486` at `4330ab2c11996007e820329cc6a84e34d395627f`
