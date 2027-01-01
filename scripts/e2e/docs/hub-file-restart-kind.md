# hub-file-restart-kind.sh

- `hub-file-restart-kind.sh`

  on a throwaway kind cluster, the clustered NATS hub of `gcp:ClusteredNatsHub` with three real servers and the pinned Pulumi: a file with accounts reaches a server only by a restart, a held server keeps its file, and an earlier file comes back by an ordinary deploy

```sh
HUB_FILE_RESTART_EVIDENCE_DIR=<dir> bash scripts/e2e/hub-file-restart-kind.sh     # → "hub file restart kind e2e: PASS in <n>s", exit 0
```

Run it on an amd64 Linux VM with privileged Docker, `kubectl`, `go`, `curl` and `tar`, such as a GitHub-hosted `ubuntu-24.04` runner.
It installs kind, the Pulumi CLI and its Kubernetes provider by their pinned digests.
The cluster has three workers, each in a zone of its own, since the hub puts one server in each zone.
The servers run NATS's own image.
`HUB_FILE_RESTART_NATS_IMAGE` names another one, by digest.
`HUB_FILE_RESTART_NATS_LAYOUT` names the directory of an OCI image layout that Bazel built, which the script imports into each node instead; this also needs `jq`.
A run that sets both variables is refused.
It gives the image a name in the import itself: with containerd 2.3, a node does not start an unnamed image that `kind load image-archive` loaded.

The workflow `.github/workflows/hub-file-restart-kind.yaml` runs it with the image `//bazel/images/nats-hub` of the same commit, the one that a release publishes for a hub.
Its `paths` decide which pull requests start it, and `gh workflow run hub-file-restart-kind.yaml --ref <branch>` starts it by hand.
A change of another file that the hub is built from, such as one of `packages/envoy/infra/core` or the shared helpers in `packages/envoy/infra/gcp/dispatch_kube.go`, does not start it.
Nor does a change of the Pulumi rows in `.github/ci-tools.yaml` alone: the list has `packages/envoy/infra/go.mod`, whose Pulumi versions those rows match.
It is not a required check, since GitHub starts no run where no path matches.

The driver is `TestHubFileOnKubernetes` in `packages/envoy/infra/gcp/clusteredhub_file_kind_test.go`.
The script builds it with `go test -c`.
Each deploy runs a preview first, and leaves the StatefulSet with one volume for the file.
Each step compares what `cat` prints in each pod with what `infra/hubfile` finds, and reads the server's start time, its last reload and its accounts from `/varz` and `/accountz`.
A step that says that a server stayed as it was waits for a signal and for no time: the StatefulSet's controller has ended its roll, and each server's pod still mounts the file that the server shows, so nothing is left to reach it.

| step | what it holds |
| :--- | :--- |
| a hub without accounts reloads a changed file | the control, on a hub of its own: the config reloader works on this cluster, and no server restarts |
| a hub starts with accounts | all three servers run the file, and `<release>-config` has no `auth.conf` |
| a roll is held after one server | the two held servers neither restart nor reload, and keep their accounts; the file has another `nats.conf` too |
| each server that restarts in the held roll keeps its file | the container of each server is killed, and then its pod is deleted |
| the way back from the middle of the roll | only the server that had the new file restarts |
| a held roll is let go | the held servers restart with the new file, and the server that has it does not |
| back to a file whose object is gone, and forward again | each by an ordinary deploy |
| a renewed certificate reaches each server by the reloader | the Secret of the WebSocket listener gets another certificate; each server then presents it, and none restarts |
