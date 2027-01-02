**Outcome:** Legion's daemon and `legion rank-readers` can read what they need of one project from three addresses under `/api/internal`: its work, the tasks it holds and its admission block.

**Why:** the two programs read these facts today at three addresses of `/api/v2`, which goes with Dispatch's old request decoder on 6 January (INFRA-10582). The new addresses have to answer in production before the programs move to them.

**Change:**
- `GET /api/internal/projects/{key}/work` answers the order in which the project's issues start. Its body is byte for byte that of `GET /api/v2/projects/{key}/rank-order`.
- Where a cycle or too many dependencies leave no order that Dispatch can read, `/work` says why in `unread`, as `rank-order` does. It adds `ranks`: the rank of each issue that is not done, and the reason for each issue that has none. They are the ranks that `POST /api/v2/projects/{key}/delivery-rank` gives the same caller. Dispatch reads a list that it refuses again in halves, 64 reads at most; the issues of a half that is still refused then stay in `ranks.unread` with that refusal, so each open issue stands in the answer once.
- `GET /api/internal/projects/{key}/held-tasks` answers the tasks of other projects' issues that the project's teams hold, in `held_tasks`. The rows are those of `GET /api/v2/projects/{key}/outside-task-grants`.
- `GET /api/internal/projects/{key}/admission-block` answers the newest admission block of the project's daemon: its entry in `GET /api/v2/legion/admission-blocks`. A project with no block is `404 ADMISSION_BLOCK_NOT_FOUND`, a new code, which the public API document leaves out.
- The three stand in the new module `projectcalls` and run on Huma, which reads their requests. An unknown query key is `400 QUERY_KEY_UNKNOWN`, and a query that cannot be read is `400 INVALID_INPUT`. The `/api/v2` addresses still answer as before.

**Proven by:** the tests of Dispatch's server on the build cluster, each against a server with a database of its own. They send each request to the new address and to its old one on the same data, and compare the two answers. `## Verification` names the tests and the run.

**Not proven:** the programs do not call these addresses yet. That is the next pull request of INFRA-10582, which merges once production serves them.

Chain: this stands on #22696 (`INFRA-10463/internal-operations` at `add6ffa9a1cb7062b96f32bae714168e48bde5b7`), which brings the mount of `/api/internal` on Huma. Once that is on `main`, the base of this one becomes `main`.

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
| `/work` without an order | same file, `TestReadOpenRanksStopsAtItsReadsAndNamesEveryOpenIssue` | 200 open issues of which 50 cannot be read: at most 64 reads, and each issue named once, in `order` or in `unread` |
| `/held-tasks` | `api/tests/access/outside_task_grants_test.go` `TestOutsideTaskRosterReturnsOnlyTheExecutingProjectGrants` | status, and each member of each row, at each step of a task's release |
| `/admission-block` | `api/tests/legion/project_admission_block_test.go` `TestTheAdmissionBlockOfAProjectIsItsEntryInTheListOfToday` | the entry of the project in the old list, and the 404 of a project without one |
| `/admission-block` | same file, `TestTheOrderOfAnAdmissionBlockIsAListWhenItNamesNothing` | an order that names no issue is `[]`, as in the old list |
| all three | `api/tests/delivery/project_work_test.go` `TestTheThreeReadsAnswerTwoUnknownProjectsAlike` | two unknown projects answer alike, with four faults in the query and without |

Runs on the build cluster, each on exactly the files of this head:

- The targets that the change reaches: 268 of 268 pass (Job `legion-rt-j5hps`, run `20270102T090424Z-14a937223727-df38`). Among them are `//:release_paths_test`, `access_test_shard_2` and `issues_test_shard_2`, which were red at the head before.
- The control, in the same run: the new tests over the handler of before and over a split with no limit. `TestReadOpenRanksStopsAtItsReadsAndNamesEveryOpenIssue` then counts 201 reads where 64 are allowed, and the empty order is `null`.

At the head before this one, `48f8cfcc51c01cf57b0aef60fe64b9e9e14e484d`, Job `legion-rt-8v47b` ran the three targets that CI had ended at their time limit. `closes_test_shard_2` and `issues_test_shard_1` pass. `issues_test_shard_2` fails in `TestMilestoneTasksAreExclusiveAndMustBeInThePlan` alone, which #22652 repaired on `main`. The base holds that repair now.

`as_of_routes_test.go` holds the change that #22550 makes to it. The walk put a recorder in the place where Huma reads the query, so it failed for each new operation.

Checks: `dispatch results --issue INFRA-10582`, at `0ee247d02530ed1451bf01505536115a34993cb5`.
