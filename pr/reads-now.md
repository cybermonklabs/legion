**Outcome:** Legion's daemon and `legion rank-readers` can read what they need of one project from three addresses under `/api/internal`: its work, the tasks it holds and its admission block.

**Why:** the two programs read these facts today at three addresses of `/api/v2`, which goes with Dispatch's old request decoder on 6 January (INFRA-10582). The new addresses have to answer in production before the programs move to them.

**Change:**
- `GET /api/internal/projects/{key}/work` answers the order in which the project's issues start. Its body is byte for byte that of `GET /api/v2/projects/{key}/rank-order`.
- Where a cycle or too many dependencies leave no order that Dispatch can read, `/work` says why in `unread`, as `rank-order` does. It adds `ranks`: the rank of each issue that is not done, and the reason for each issue whose own rank cannot be read. They are the ranks that `POST /api/v2/projects/{key}/delivery-rank` gives the same caller.
- `GET /api/internal/projects/{key}/held-tasks` answers the tasks of other projects' issues that the project's teams hold, in `held_tasks`. The rows are those of `GET /api/v2/projects/{key}/outside-task-grants`.
- `GET /api/internal/projects/{key}/admission-block` answers the newest admission block of the project's daemon: its entry in `GET /api/v2/legion/admission-blocks`. A project with no block is `404 ADMISSION_BLOCK_NOT_FOUND`, a new code.
- The three stand in the new module `projectcalls` and run on Huma, which reads their requests. An unknown query key is `400 QUERY_KEY_UNKNOWN`. The `/api/v2` addresses still answer as before.

**Proven by:** the tests of Dispatch's server on the build cluster, each against a server with a database of its own. They send each request to the new address and to its old one on the same data, and compare the two answers. `## Verification` names the tests and the run.

**Not proven:** the programs do not call these addresses yet. That is the next pull request of INFRA-10582, which merges once production serves them.

Chain: this stands on the branch `INFRA-10463/internal-operations` at `6bace8aa50a8c4eec9ff06bff587418afa79514b`, which brings the mount of `/api/internal` on Huma. INFRA-10463 opens that pull request. Once it is on `main`, the base of this one becomes `main`.

## Contract change census

The contract is three new addresses under `/api/internal` and one new refusal code. Nothing that exists changes its address, its members or its answer.

| Address | What it takes over | Who will call it |
| --- | --- | --- |
| `GET /projects/{key}/work` | `GET /api/v2/projects/{key}/rank-order`, and `POST /api/v2/projects/{key}/delivery-rank` where there is no order | the daemon, `legion rank-readers` |
| `GET /projects/{key}/held-tasks` | `GET /api/v2/projects/{key}/outside-task-grants` | the daemon |
| `GET /projects/{key}/admission-block` | `GET /api/v2/legion/admission-blocks` | `legion rank-readers` |

- **Producer:** the module `projectcalls` of Dispatch's server. `dispatchops/projectcalls` declares the three, and the handlers stand in `api/issues` and `api/legion`, on the code of the old routes.
- **Readers today:** none. `git grep -lE '(projects/[^ ]*|internalProjectPath\([a-z]+\) ?\+ ?")/(work|held-tasks|admission-block)\b' -- packages plugins scripts skills docs` at this head finds the declarations, their tests, the published documents, the four hint files of the old addresses, the changelog fragment and six recorded transcripts in `packages/daemon/internal/claudebridge/testdata` that match by chance.
- **Types for the readers:** `dispatchwire/issues` (`ProjectWork`, `OpenRanks`), `dispatchwire/report` (`HeldTasks`) and `dispatchwire/legion` (`ProjectAdmissionBlock`), which import the standard library alone.
- **Order of the rollout:** this server first, then the two programs, then the deletion of the three old addresses.

## Verification

Each answer against its old address on the same data, under `packages/envoy/internal/dispatch/`:

| Address | Test | What it compares |
| --- | --- | --- |
| `/work` | `api/tests/delivery/project_work_test.go` `TestTheWorkOfAProjectIsTheOrderOfToday` | status and whole body with `rank-order`, for 12 callers and projects |
| `/work` without an order | same file, `TestTheWorkOfAProjectWithNoOrderGivesTheRanksOfToday` | `unread` with `rank-order`, and `ranks` with the answer of `delivery-rank` |
| `/work` without an order | `deliveryrank/load_test.go` `TestReadOpenRanks` | the ranks themselves, with a cycle, with too many dependencies, and with 2,001 open issues |
| `/held-tasks` | `api/tests/access/outside_task_grants_test.go` `TestOutsideTaskRosterReturnsOnlyTheExecutingProjectGrants` | status, and each member of each row, at each step of a task's release |
| `/admission-block` | `api/tests/legion/project_admission_block_test.go` `TestTheAdmissionBlockOfAProjectIsItsEntryInTheListOfToday` | the entry of the project in the old list, and the 404 of a project without one |
| all three | `api/tests/delivery/project_work_test.go` `TestTheThreeReadsAnswerTwoUnknownProjectsAlike` | two unknown projects answer alike, with four faults in the query and without |

The run on the build cluster at this head is going on. Its result comes here with the handoff.

Not this change's:
- `sight_test_shard_1` `TestEventAnswersNameNothingThatTheListenerLeavesOut` fails on `main` too; #22521 repairs it.
- `access_test_shard_2` can wait in `TestADocumentWritesReadOfItsWritersGrantsIsInItsObservedAuthTime` until its deadline; #22583 repairs it.
- `as_of_routes_test.go` holds the change that #22550 makes to it. The walk put a recorder in the place where Huma reads the query, so it failed for each new operation.

Checks: `dispatch results --issue INFRA-10582`, at `07c3400a051a90b9c17e2bf732b1066a4ea00e31`.


