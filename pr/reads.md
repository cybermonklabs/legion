**Outcome:** Legion's daemon and `legion rank-readers` can read what they need of one project from three addresses under `/api/internal`: its work, the tasks it holds and its admission block.

**Why:** the two programs read these facts today at three addresses of `/api/v2`, which goes with Dispatch's old request decoder on 6 January (INFRA-10582). The new addresses have to answer in production before the programs move to them.

**Change:**
- `GET /api/internal/projects/{key}/work` answers the order in which the project's issues start. Its body is byte for byte that of `GET /api/v2/projects/{key}/rank-order`.
- Where a cycle or too many dependencies leave no order that Dispatch can read, `/work` says why in `unread`, as `rank-order` does. It adds `ranks`: the rank of each issue that is not done, and the reason for each issue whose own rank cannot be read. They are the ranks that `POST /api/v2/projects/{key}/delivery-rank` gives the same caller.
- `GET /api/internal/projects/{key}/held-tasks` answers the tasks of other projects' issues that the project's teams hold, in `held_tasks`. The rows are those of `GET /api/v2/projects/{key}/outside-task-grants`.
- `GET /api/internal/projects/{key}/admission-block` answers the newest admission block of the project's daemon: its entry in `GET /api/v2/legion/admission-blocks`. A project with no block is `404 ADMISSION_BLOCK_NOT_FOUND`, a new code.
- The three stand in the new module `projectcalls` and run on Huma, which reads their requests. An unknown query key is `400 QUERY_KEY_UNKNOWN`. The `/api/v2` addresses still answer as before.

**Proven by:** @@PROVEN@@

**Not proven:** the programs do not call these addresses yet. That is the next pull request of INFRA-10582, which merges once production serves them.

Chain: @@CHAIN@@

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

@@VERIFICATION@@

Checks: `dispatch results --issue INFRA-10582`, at `@@HEAD@@`.
