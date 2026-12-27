# pack-memory-job.sh

- `pack-memory-job.sh`

  git and jj stay within memory in a large workspace under gVisor, measured as one Kubernetes Job on the caller's worker image digest, under the [rules for running a workload from a role](../../../docs/kubernetes/running-a-workload-in-the-cluster-from-a-role.md), for the checks `c-git-rows`, `c-jj-snapshot-memory`, `c-handoff-head-read-memory` and `c-budget-under-gvisor`:
  the image's own `legion workspace-init cache` and `provision` make the clone and jj workspace on the Job's disk volume, as an issue pod's are made, with each jj command of provisioning measured through a measuring `jj` first on `PATH`;
  for `c-pack-window-config` and `c-release-source`, the image's `git config --system --get` of the four pack settings, and its `jj --version` against `worker.Dockerfile`'s `ARG JJ_TOOL`;
  under the role's own `GIT_CONFIG` block, which the harness builds from its checkout (`go run ./internal/runtime/sandbox/rolegitconfig` in `packages/daemon`), the four pack settings read at command scope, beside the clone's values;
  `git log --first-parent -- <file>`, `git status`, a push of a new commit to a `git daemon` outside every measured process tree, and a fetch from GitHub of the default branch's newer commits (100 MiB or more) into a clone lacking them, each with the role's settings and with git's defaults forced;
  on the workspace and on a copy of the provisioning root, the same edits, then `jj diff`, `jj diff --name-only`, a commit made and pushed with git, and `handoff-record.ts`'s `STANDING` read, with the image's jj on the workspace and with jj `0.45.1-sami.20260910-043938` on the copy;
  and R10's rows: five role commands (`jj --ignore-working-copy file list -r @-`, the `STANDING` read, `jj new`, `jj diff` after edits in two directories and `jj --ignore-working-copy log -r '::@-' -- <walk file>`) and provisioning's jj commands replayed on a fresh clone, each on a copy of its own, with jj `0.46.0-sami.20261008-234600`, the control, and the image's jj at `JJ_PACK_MAPPED_LIMIT` `64m`, `256m`, `512m` and `1g`.
  Needs a pod whose projected credential may create a Job (`kubectl -n <namespace> auth can-i create jobs` answers `yes`), `go` and a checkout of the head measured, the image to measure by digest (`--image`, from the `Worker Image` run's `Record digest` step), and the deployment's compute class, storage class, labels and annotations (`--node-selector`, `--storage-class`, `--label`, `--annotation`), whose values are in that deployment's own declaration and in no file of this repository.
  `--repo` and `--walk-file` name another public repository and file than firefox's;
  `--dry-run` renders the manifest, validates it with `kubectl` (the namespace's admission where this pod may create a Job, else `kubectl`'s own schema), creates nothing, and exits.
  When admission sends the Job through MultiKueue, the harness reads its Workload to locate the worker.
  Pod and log reads prefer the exact worker context, then one context ending in `_<worker>`.
  With no matching context or no successful context listing, the harness keeps its current-context pod reads.
  Multiple suffix matches without an exact match, or selection of the manager's current context as the worker, stops the run.
  Creation and Job-condition reads stay on the caller's selected manager.
  A routed run starts [`lib/job-worker-capture.sh`](./lib/job-worker-capture.md) before manager completion to retain worker evidence before retirement.
  The helper requires Linux Python 3, `waitid(WNOWAIT)`, `/proc` and child-subreaper support.
  Missing invocation marks or incomplete newest-attempt evidence refuse the measurement.
  Unproved reader settlement keeps the Job and `$work`.
  Legion pod only

## How it measures

Copies hardlink the clone's packs and `cp -a` the rest; a disk too small stops it.
Each measured command runs under GNU time and `lib/pack-memory-peak.py`, which every 0.1 s stops its tree (lest jj's chunk churn be read twice) to read `smaps`, and prints its largest total, that sample's pack `Rss` and anonymous memory, each part's peak, each process's split, the time stopped and the pod's cgroup charge;
with the settings, a git row holds when the pod's charge, or the push's own tree, is under 2 GiB, and an image jj row when both figures are; a control under 2 GiB (git) or the pack (jj) is void.
An R10 row holds when its stdout equals the control row's, its pack figure (largest pack `Rss`) is within its budget plus 8 MiB per object store plus 32 MiB, and its derived figure (GNU time's peak less its largest anonymous and other-file memory) within that plus 128 MiB; a control under 90% of the pack fails.
The probe the Job runs is `pack-memory-probe.sh` beside the harness, which writes it and the sampler into the Job's command, since a Job holds no checkout to read them from, so the three files are one recipe and none is changed without the others;
the harness refuses to run when `packages/pi-shared/src/handoff-record.ts` no longer builds the command the probe copies.
