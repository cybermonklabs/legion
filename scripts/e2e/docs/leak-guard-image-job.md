# leak-guard-image-job.sh

- `leak-guard-image-job.sh`

  the published worker image's own `git` and `jj` refuse a push the shared public leak check refuses and clear a push that can only write to a local path, driven as one Kubernetes Job on the image digest the caller names, under the rules of `docs/kubernetes/running-a-workload-in-the-cluster-from-a-role.md`, "Running a workload in the cluster from a role":
  k1 — a commit whose message carries an invented host, one whose author identity carries it, one whose only hit is an added line of a tracked file, one whose only hit is the branch name, and a clean one — under `git push` and under `jj git push` in each shape jj's own help in that image enumerates (the bare shape, `--all`, `--change`, `--named` and `--deleted`, the last a ref change with no commit), with `git ls-remote` read before and after every push, the added-line case and the branch-name case reported as checks of their own, each refusal the shared check's, naming the record the stand-in check found the host in, and the run failed outright where a shape the script drives is gone from jj;
  the same pushes under a stand-in check that clears every call, which land with no `LEAK CHECK` line printed;
  k7's two setup failures at those same call sites, on the clean case — the stand-in check removed so that none resolves, and a stand-in that exits 2 for an internal error — each of which must refuse under both commands as a setup failure (`LEAK CHECK SETUP ERROR`) and name the failure it met;
  and a `jj gerrit upload` of the message case run with `--config git.executable-path=/usr/bin/git`, which the image's jj wrapper must refuse before the upload starts, with exit 2, its `LEAK CHECK SETUP ERROR` line saying `git.executable-path is /usr/bin/git`, and the remote unchanged.

  - One case, `local-path`, is the added-line case from a repository whose every remote is a local bare repository, pushed to that repository by its path with `git push` and with `jj git push --bookmark`, with the stand-in check that refuses the host named.
    The hook clears a push that can only write to a local path before the guard runs, so each push lands with no `LEAK CHECK` line printed.
    Every case but this one and `jj-push-author-from-trailer` pushes to its bare repository through a `git daemon` the probe starts inside the Job on 127.0.0.1, at a URL with a host (`git://127.0.0.1:<port>/<case>/origin.git`), so the hook reads it on both arms.

  - One more case, `jj-push-author-from-trailer`, drives the push step of `legion jj` in a repository of its own whose one remote is a local bare repository: one identity makes a commit with `jj new`, the implementer's identity describes it with `jj commit -m` and a `Legion-Role: implementer` trailer, and `jj git push --bookmark` sends it with `LEGION_ROLE_IDENTITIES` set for that push alone and no shared check named.
    The remote commit's author must be the implementer's identity, which the step sets, and the push must print the step's `legion jj: implementer: ` line and no `LEAK CHECK` line: the head's hook clears the push, and the control's guard finds nothing to say of it.

  - Where `kubectl`'s current context is a MultiKueue manager, the create answers `spec.managedBy: kueue.x-k8s.io/multikueue`, and the manager holds the Job and its Workload and no pod: the worker that the Workload's `status.clusterName` names runs a copy of the Job and the copy's pod, and deletes both, with the pod's log, seconds after the Job ends.
    So the harness waits for that placement with no bound of its own but `kubectl wait`'s longest, a week, since a Job in the manager's queue has not failed.
    It reads the pod through the context named exactly as the worker, or through one context ending in `_<worker>` when no exact name exists.
    It watches the pod's states there and follows its log while its container runs, and it creates, reads and deletes the Job on the manager.
    A worker with no context is refused with exit 2, unless `--log-project` names the project whose Cloud Logging holds the workers' logs.
    Then the harness reads no pod: it waits for the Job's end on the manager and takes the verdict from the log in Cloud Logging, where a log without its `JOB-RESULT` line decides nothing.
    A worker with multiple suffix matches but no exact match, or whose selected context is the manager's own is refused with exit 2.
    A Job managed by another controller is also refused.
    The Job is then deleted, and no pod is read anywhere else.
    Under a manager, run it as `KUBECONFIG=<manager kubeconfig>:<worker kubeconfigs> bash scripts/e2e/leak-guard-image-job.sh --namespace <build namespace> …`, with the manager's kubeconfig first, so that its context is the current one.

  The Job runs no launcher, so the daemon hands it no shared check.
  It writes stand-ins into its `emptyDir`:
  a shared check that clears every call, one that refuses a push naming the invented host (it reads the pushed commits with `git log` and names the record it found the host in), and one that exits 2.
  The probe the Job runs is `leak-guard-image-probe.sh` beside the harness, which reads it in and writes it into the Job's command, since a Job holds no checkout to read it from, so the two files are one recipe and neither is changed without the other.
  Needs a pod whose projected credential may create a Job (`kubectl -n <namespace> auth can-i create jobs` answers `yes`), the image to prove by digest (`--image`, from the `Worker Image` run's `Record digest` step), and the deployment's compute class (`--node-selector`), whose value is in that deployment's own declaration and in no file of this repository.
  Each arm also runs a negative control in the same Job: a `jj git push` of the message case with `/opt/legion/bin` taken off `PATH`, so the real jj and the real git push with no wrapper and no hook, which must land on the scratch remote.
  Its second negative control (`--control`) is main's published image of the base the change merges onto (`git merge-base <head> origin/main`), by digest, which is the image of the newest commit at or below the base that has one where no later commit changes `packages/daemon/docker/worker.Dockerfile` or any file its build reads, since a base need not have an image of its own; the `worker_image / build` job of that commit's `Release Packages` run logs its digest (the harness's header says how to read it):
  it carries the wrappers and the hook, so every case gets the head's verdict on it.
  A run without `--control` proves only the head;
  `--dry-run` renders the manifest and validates it with `kubectl` without creating anything.
  Legion pod only
