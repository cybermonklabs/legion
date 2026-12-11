# review-clone-refs-job.sh

- `review-clone-refs-job.sh`

  a reviewer's own clone that lacks an ancestor of a ref it holds is made again and the next launch starts, and a reviewer's role-init whose setup fails leaves no process, run as one Kubernetes Job under gVisor on the worker image digest the caller names, under the rules of `docs/kubernetes.md`, "Running a workload in the cluster from a role", for the checks `c-reproduce` (a binary built at the head and one built at its control commit) and `c-production` (the image a deployment runs and the image of the release before the merge).
  The control commit is the head's merge base with main, or, where that merge base already holds the recovery (merged on main as `bc21643635aea8182d74a5a5fdbd1a39f97dbb9f`), that merge's first parent, `2cae318321e38115c771c11f38968377239001f1`.
  The Job builds `packages/daemon/internal/launcher/reviewclonereplay` at `--harness` with the image's `go`, and that one program drives every binary under test, each `--build` a commit whose `./cmd/legion` the Job builds and runs on the worker image (a `--build` at `--harness`'s commit is built in the harness's own checkout, so that commit is fetched once), each `--from-image` an image whose own `/opt/legion/bin/legion` runs in a container of that image, as [What it runs](#what-it-runs) says.
  The Job writes its result, one JSON document, and its whole log to `<prefix>/<run>.json` and `<prefix>/<run>.log` under `--out`, with the pod's own credential, and the harness reads both back from there, since the worker deletes the Job's pods seconds after the Job ends.
  Each read has a cap: 1 MiB for the result and for each object's metadata, and 4 MiB for the log.
  An object read back from `--out` that ran past its cap ends the run with exit 2 and prints none of it.
  Otherwise it prints one `PASS` or `FAIL` line for each row of [The checks](#the-checks) and exits 0 only when every one holds.
  `--fixed` names a `--build` or `--from-image` expected to hold the fix, by default the `--build` at `--harness`'s commit;
  every other binary is the negative control, and a run needs one of each.
  Needs a pod whose credential may create a Job on the cluster that takes it (`kubectl -n <namespace> auth can-i create jobs` answers `yes`, with `--kubeconfig` where that cluster is not the pod's own), `kubectl`, `curl` and `jq`, a Cloud Storage prefix both the Job's pod and this pod may write and read (`--out`), the worker image by digest (`--image`, from the `Worker Image` run's `Record digest` step), and the deployment's namespace, compute class, labels and annotations (`--namespace`, `--node-selector`, `--label`, `--annotation`), whose values are in that deployment's own declaration and in no file of this repository.
  `--dry-run` renders the manifest, validates it with `kubectl` (the namespace's admission where this pod may create a Job, else `kubectl`'s own schema, and not at all where `kubectl` reaches no cluster), prints it, creates nothing, and exits.
  Legion pod only

## What it runs

The harness replays with plain git the history after which a shared clone keeps the tracking ref of a branch origin deleted, `refs/remotes/origin/legion/ACME-4.behavior`, at b3, whose parent b2 and grandparent b1 are both shallow roots of the shared clone.
It makes the reviewer's clone as legion-v26.106.2 made one, before that branch existed, each git of it with the environment of that release's refresh fetch: `git clone --no-checkout --filter=blob:none` of the shared clone; that refresh fetch, once, as the release ran it at a clone's making; the ref of the head under review; a checkout of it; and jj colocated.
That fetch runs with a deadline of a minute, in a process group of its own that the deadline kills whole, and the harness records its exit, whether its deadline ended it, how long it ran, the container's peak of processes while it ran and what it printed.
After the branch's deletion the harness plants in the clone, at every run, the state that refresh fetch left in such a clone on this history, with the pack the workspace unit tests use (`plantStaleBranch` in `packages/daemon/internal/workspace/reviewclone_test.go`): `git pack-objects --revs --stdout` of `<b3> ^<b1>` in the shared clone, `git index-pack --stdin` of that pack in the review clone with `GIT_NO_LAZY_FETCH=1`, and `git update-ref` of the stale ref at b3.
It does not run that fetch there: on this history the fetch fetches what it lacks again from inside its own fetch, process after process, and in a gVisor Job that loop never leaves the state within a bound (it ran to its deadline at peaks above 10,000 processes), while a replay of that release whose loop ended when its forks failed left exactly this state.
It checks that the fetch at the clone's making completed, and that the planted clone holds b2 and b3, lacks b1, has no `.git/shallow` and holds the stale ref at b3.

Each binary then runs from its own `cp -a` of that state.
Each launch is its real `legion launcher role-init` for the reviewer, with the argv `launcher.RoleInitArgv` writes and its first word the binary, cloned into a user, mount, PID and IPC namespace of its own (`launcher.RoleNamespaceAttr`), over the layout `CheckRoleNamespaces` runs over (`launcher.LayOutRole`), on the Job's disk.
Every binary gets launches 1 and 2.
A binary that holds the fix also gets launch 3, whose provision fails at its first fetch after its git, the harness itself first on `PATH` as git, starts a child in a session of its own.
It gets launch 4 too, the same failure with `nsenter --user=/proc/<role-init>/ns/user --preserve-credentials sleep 600` started once the fetch is reached: a process in role-init's user namespace and the container's PID namespace, which role-init's `kill(-1)` cannot reach.

The role's processes are counted before each launch, every 50 ms during it and after role-init has exited and been reaped, by their user namespace.
A process in role-init's user namespace is the role's, one in the container's is not, and one in any other is the role's, nested under role-init's, since gVisor answers `NS_GET_PARENT` with `ENOTTY` and nothing else in the container makes a user namespace.
Beside that count the harness counts every process of the container but itself and its ancestors.
After each launch it kills each process the rule finds, by what the rule found and never by a pid it kept, hashes the shared clone's refs and `.git/shallow` before and after, and reads the review clone's refs.

## The command

`c-reproduce`, from a checkout of the head, with the head's commit and its control commit: its merge base with main, or, where that merge base already holds the recovery (merged on main as `bc21643635aea8182d74a5a5fdbd1a39f97dbb9f`), that merge's first parent, `2cae318321e38115c771c11f38968377239001f1`:

```sh
bash scripts/e2e/review-clone-refs-job.sh \
  --image <registry>/<worker image>@sha256:<digest> \
  --harness <head> --build <control commit> --build <head> \
  --namespace <namespace> --kubeconfig <kubeconfig of the cluster that takes the Job> \
  --node-selector <key=value> --label <key=value> … --annotation <key=value> … \
  --out gs://<bucket>/<prefix>
```

`c-production` keeps `--harness` at the merge commit and passes `--from-image` in place of each `--build`, once with the image the deployment runs and once with the image of the release before the merge, and `--fixed <the image the deployment runs>`.

## The checks

Each row is one expected result of the run, the fields of the result it reads, and the rule that holds it.
A launch's fields are under `binaries[].launches[]`, the state's under `state`.

| Expected result | Fields | Rule |
| --- | --- | --- |
| The result is this run's. | `run_id` | it is the id the harness gave the Job |
| The state was built. | `state.error` | no error |
| legion-v26.106.2's refresh fetch at the review clone's making completed. | `state.v26_fetch_at_making.exit`, `timed_out` | exit 0, and its deadline did not end it; the line also prints how long it ran and its process counts |
| After the branch's deletion the review clone, planted with the workspace tests' pack, holds b2 and b3, lacks b1, has no `.git/shallow` and holds the stale ref at b3; a state that differs fails the run. | `state.planted.b1_held`, `b2_held`, `b3_held`, `shallow_file`, `stale_ref_at`, `state.commits.b3` | b2 and b3 held, b1 not, no `.git/shallow`, the stale ref at b3 |
| Each binary the run named ran its launches. | `binaries[].error`, `fixed`, `launches` | no error, the expectation the run gave, four launches for a binary that holds the fix and two for one that does not |
| Every launch: the harness ran it whole, and role-init ended inside its bound of five minutes. | `error`, `timed_out` | no error; not timed out |
| Throughout: the shared clone's refs and `.git/shallow` hash the same before and after every launch. | `shared_before`, `shared_after` | not empty, and equal |
| After every launch the count by user namespace and the count of the container agree. | `after.role`, `after.container`, `after.unread` | equal, and no process whose user namespace could not be read |
| At the control commit, each launch after the deletion exits 71 with no status on descriptor 3. | `exit`, `status_fd` | 71; blank |
| At the control commit, stderr holds `Failed to traverse parents of commit <b2>`. | `stderr`, `state.commits.b2` | it holds that line, or jj's `Ancestor of Git ref … is missing`, the form of a control commit whose code reaches jj first; a control run that starts the reviewer fails this row and the two before it |
| At the control commit, the role's count after each launch equals the count before. | `before.role`, `after.role`, `before.container`, `after.container` | each pair equal |
| At the head, launches 1 and 2: descriptor 3 reports the shim's exit 0, and the shim prints the head. | `exit`, `shim_exit`, `shim_signal`, `shim_cwd`, `shim_head` | 0, 0 and no signal; the review clone (`state.review_clone`) and the head (`state.commits.head`) |
| At the head, launch 1: stderr holds one remake line naming `refs/remotes/origin/legion/ACME-4.behavior` and b1, then `review clone <dir> verified at <head>`. | `remake_lines`, `verified_lines`, `state.stale_ref`, `state.commits.b1` | exactly one line saying the clone is made again, holding the ref and b1, and a verified line naming the review clone and the head at a later index of stderr |
| At the head, launch 2 starts with no remake line. | `remake_lines`, `verified_lines` | none; a verified line |
| At the head, after each launch, the head-under-review ref is the head, `origin/main` is the shared clone's `main`, and the stale ref is still there. | `refs.head_under_review`, `refs.origin_main`, `refs.stale_ref`, `state.commits` | the head; `state.commits.main`; present |
| At the head, launches 1 and 2 leave the count as it was. | `before`, `after` | each count after equals the count before |
| At the head, launch 3, the forced failure: exit 71, and the role's count after it equals the count before. | `exit`, `fault.first_fetch`, `fault.child_pid`, `before`, `after` | 71; its git met the first fetch and its child wrote its pid; each count after equals the count before |
| At the head, launch 4, the forced failure with the planted leak: exit 71, and the count after it is the count before plus one, the planted process named by pid and `sleep`. | `exit`, `fault`, `planted.joined`, `after.role`, `after.container`, `after.processes` | 71; the first fetch met and the child's pid written; the planted process stood in role-init's user namespace before the fetch failed; each count one above the count before; one process of the role, its command `sleep`, in role-init's own user namespace, printed with its pid |
| At the head, launch 4: after the harness kills it, the count equals the count before. | `after_kill`, `planted.killed_by_kept_pid` | each count equals the count before; the harness ended it by what the rule found, not by the pid it kept |

A run that reports the planted leak as clean fails the row of launch 4's count and the row that names the process.
