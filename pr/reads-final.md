**Outcome:** Legion's daemon and `legion rank-readers` can read what they need of one project from three addresses under `/api/internal`: its work, the tasks it holds and its admission block.

**Why:** the two programs read these facts today at three addresses of `/api/v2`, which goes with Dispatch's old request decoder on 6 January (INFRA-10582). The new addresses have to answer in production before the programs move to them.

**Change:**
- `GET /api/internal/projects/{key}/work` answers the order in which the project's issues start. Its body is byte for byte that of `GET /api/v2/projects/{key}/rank-order`.
- Where a cycle or too many dependencies leave no order that Dispatch can read, `/work` says why in `unread`, as `rank-order` does. It adds `ranks`: the rank of each issue that is not done, and the reason for each issue whose own rank cannot be read. They are the ranks that `POST /api/v2/projects/{key}/delivery-rank` gives the same caller.
- `GET /api/internal/projects/{key}/held-tasks` answers the tasks of other projects' issues that the project's teams hold, in `held_tasks`. The rows are those of `GET /api/v2/projects/{key}/outside-task-grants`.
- `GET /api/internal/projects/{key}/admission-block` answers the newest admission block of the project's daemon: its entry in `GET /api/v2/legion/admission-blocks`. A project with no block is `404 ADMISSION_BLOCK_NOT_FOUND`, a new code.
- The three stand in the new module `projectcalls` and run on Huma, which reads their requests. An unknown query key is `400 QUERY_KEY_UNKNOWN`, and a query that cannot be read is `400 INVALID_INPUT`. The `/api/v2` addresses still answer as before.

**Proven by:** the tests of Dispatch's server on the build cluster, each against a server with a database of its own. They send each request to the new address and to its old one on the same data, and compare the two answers. `## Verification` names the tests and the run.

**Not proven:** the programs do not call these addresses yet. That is the next pull request of INFRA-10582, which merges once production serves them.

Chain: this stands on #22696 (`INFRA-10463/internal-operations` at `79da1a88ab76f30d5b0619bd77688e1b063b3f0f`), which brings the mount of `/api/internal` on Huma. Once that is on `main`, the base of this one becomes `main`.

## Contract change census

The contract is three new addresses under `/api/internal` and one new refusal code. Nothing that exists changes its address, its members or its answer.

| Address | What it takes over | Who will call it |
| --- | --- | --- |
| `GET /projects/{key}/work` | `GET /api/v2/projects/{key}/rank-order`, and `POST /api/v2/projects/{key}/delivery-rank` where there is no order | the daemon |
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

Runs on the build cluster, each on exactly the files of this head:

- The targets that the change reaches: 236 of 241 pass. Five ended at a time limit, with ten targets at a time.
- Those five again, three at a time: `rest_test_shard_1`, `delivery_test_shard_1`, `answers_at_a_cut_1_test` and `caller_reads_10_test` pass. `access_test_shard_2` ended at its time limit again.
- `access_test_shard_2` with the one test file of #22583 added, and nothing else: it passes, in 94 s.

CI at this head:

- `ci` is red for one target, `//:release_paths_test`. Two packages that came from `main` are missing in the list of release paths. #22683 repairs the list on `main`; the base branch does not have it yet.
- The job "Larger package tests", which is not required, ended six targets at about 300 s. `access_test_shard_2` is explained above. `legion_test_shard_2` and `routes_test_shard_2` pass on the cluster. `closes_test_shard_2` and `issues_test_shard_1` and `_2` were not in the runs above: a run of them at this head has started, and its result goes to the issue.

Not this change's:
- `access_test_shard_2` waits in `TestADocumentWritesReadOfItsWritersGrantsIsInItsObservedAuthTime` for 240 s, and the tests after it have no time left. #22583 repairs that test on `main`.
- `as_of_routes_test.go` holds the change that #22550 makes to it. The walk put a recorder in the place where Huma reads the query, so it failed for each new operation.

Checks: `dispatch results --issue INFRA-10582`, at `48f8cfcc51c01cf57b0aef60fe64b9e9e14e484d`.


