# leak-guard-image-job.sh

- `leak-guard-image-job.sh`

  the published worker image's own `git` and `jj` refuse a push that names something private and clear a push that can only write to a local path, driven as one Kubernetes Job on the image digest the caller names, under the rules of `docs/kubernetes.md`, "Running a workload in the cluster from a role":
  k1 of dispatch://INFRA-1527 — a commit whose message carries a refusable Tailscale MagicDNS host, one whose author identity carries it, one whose only hit is an added line of a tracked file, one whose only hit is the branch name, and a clean one — under `git push` and under `jj git push` in each shape jj's own help in that image enumerates (the bare shape, `--all`, `--change`, `--named` and `--deleted`, the last a ref change with no commit), with `git ls-remote` read before and after every push, the added-line case and the branch-name case reported as checks of their own, each refusal naming the record, the class, the text the rule matched and the line it stands on, and the run failed outright where a shape the script drives is gone from jj;
  a refusable push with no rule file named, which lands with no `LEAK CHECK` line printed;
  k7's four setup failures at those same call sites, on the clean case — the stand-in check removed so that none resolves, a stand-in that exits 2 for an internal error, and `LEGION_PRIVATE_NAME_RULES_FILE` naming a missing file or a file that is no TOML — each of which must refuse under both commands as a setup failure (`LEAK CHECK SETUP ERROR`) and name the failure it met;
  and a `jj gerrit upload` of the message case run with `--config git.executable-path=/usr/bin/git`, which the image's jj wrapper must refuse before the upload starts, with exit 2, its `LEAK CHECK SETUP ERROR` line saying `git.executable-path is /usr/bin/git`, and the remote unchanged.

  - One case, `local-path`, is the one where the two arms part: the added-line case from a repository whose every remote is a local bare repository, pushed to that repository by its path with `git push` and with `jj git push --bookmark`, with the Job's rule file named and no shared check.
    The head's hook clears a push that can only write to a local path, so on the head's image each push lands with no `LEAK CHECK` line printed.
    On the control's image, whose hook reads every push, the rules refuse it, naming the record, the class, what matched and its line.
    A control that lands it was built with the change, and a head that refuses it was built without it.
    Every case but this one and `jj-push-author-from-trailer` pushes to its bare repository through a `git daemon` the probe starts inside the Job on 127.0.0.1, at a URL with a host (`git://127.0.0.1:<port>/<case>/origin.git`), so the hook reads it on both arms.

  - One more case, `jj-push-author-from-trailer`, drives the push step of `legion jj` in a repository of its own whose one remote is a local bare repository: one identity makes a commit with `jj new`, the implementer's identity describes it with `jj commit -m` and a `Legion-Role: implementer` trailer, and `jj git push --bookmark` sends it with `LEGION_ROLE_IDENTITIES` set for that push alone and no shared check or rule file named.
    The remote commit's author must be the implementer's identity, which the step sets, and the push must print the step's `legion jj: implementer: ` line and no `LEAK CHECK` line: the head's hook clears the push, and the control's guard finds nothing to say of it.

  - Where `kubectl`'s current context is a MultiKueue manager, the create answers `spec.managedBy: kueue.x-k8s.io/multikueue`, and the manager holds the Job and its Workload and no pod: the worker that the Workload's `status.clusterName` names runs a copy of the Job and the copy's pod, and deletes both, with the pod's log, seconds after the Job ends.
    So the harness waits for that placement with no bound of its own but `kubectl wait`'s longest, a week, since a Job in the manager's queue has not failed, and reads the pod in the one context of `KUBECONFIG` whose name is the worker's or ends in `_<worker>`: it watches the pod's states there and follows its log while its container runs, and it creates, reads and deletes the Job on the manager.
    A worker that no context names, or that two name, or whose context is the manager's own, is refused with exit 2, and so is a Job that another controller manages; the Job is then deleted, and no pod is read anywhere else.
    Under a manager, run it as `KUBECONFIG=<manager kubeconfig>:<worker kubeconfigs> bash scripts/e2e/leak-guard-image-job.sh --namespace <build namespace> …`, with the manager's kubeconfig first, so that its context is the current one.
    `scripts/leak-guard-image-job.test.sh` runs the harness against a stand-in `kubectl` that answers as such a manager and its worker do, and as a cluster that runs its Job itself.

  The Job runs no launcher, so the daemon hands it neither the shared check nor the deployment's rule file.
  It writes a stand-in of each into its `emptyDir`:
  a shared check that clears every call, and a rule file of one rule, for the invented host, which k1's cases name in `LEGION_PRIVATE_NAME_RULES_FILE`.
  The probe the Job runs is `leak-guard-image-probe.sh` beside the harness, which reads it in and writes it into the Job's command, since a Job holds no checkout to read it from, so the two files are one recipe and neither is changed without the other.
  Needs a pod whose projected credential may create a Job (`kubectl -n <namespace> auth can-i create jobs` answers `yes`), the image to prove by digest (`--image`, from the `Worker Image` run's `Record digest` step), and the deployment's compute class (`--node-selector`), whose value is in that deployment's own declaration and in no file of this repository.
  Each arm also runs a negative control in the same Job: a `jj git push` of the message case with `/opt/legion/bin` taken off `PATH`, so the real jj and the real git push with no wrapper and no hook, which must land on the scratch remote.
  Its second negative control (`--control`) is main's published image of the base the change merges onto (`git merge-base <head> origin/main`), by digest, which is the image of the newest commit at or below the base that has one where no commit after it changes a file the worker image builds from (`packages/daemon/docker/worker.Dockerfile` and its inputs, held by `.github/scripts/check-image-trigger-paths.sh`), since a base need not have an image of its own; the `worker_image / build` job of that commit's `Release Packages` run logs its digest (the harness's header says how to read it):
  it carries the wrappers and the hook, and its `legion` runs the rule file the Job names, as the head's does, so every case gets the head's verdict on it but `local-path`.
  A run without `--control` proves only the head;
  `--dry-run` renders the manifest and validates it with `kubectl` without creating anything.
  Legion pod only

  - The labels `owner` and `project` on each arm's Job and on its pod template: the login of the person who answers for the run (`--owner`, with no default), and the key of the project the run is for (`--project`, else `LEGION_PROJECT`).
    It refuses a run that lacks either, or whose value breaks the rule of a label value (a lower-case letter first, a lower-case letter or a digit last, and only lower-case letters, digits, `_` and `-` between, at most 63 characters), before it reads or writes the cluster.
