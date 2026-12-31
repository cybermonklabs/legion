# hub-file-restart-kind.sh

- `hub-file-restart-kind.sh`

  on a throwaway kind cluster, the clustered NATS hub of `gcp:ClusteredNatsHub` with three real servers and the pinned Pulumi: a file with accounts reaches a server only by a restart, a held server keeps its file, and an earlier file comes back by an ordinary deploy

```sh
HUB_FILE_RESTART_EVIDENCE_DIR=<dir> bash scripts/e2e/hub-file-restart-kind.sh     # → "hub file restart kind e2e: PASS in <n>s", exit 0
```

Run it on an amd64 Linux VM with privileged Docker, `kubectl`, `go`, `curl` and `tar`, such as a GitHub-hosted `ubuntu-24.04` runner.
It installs kind, the Pulumi CLI and its Kubernetes provider by their pinned digests.
The cluster has three workers, each in a zone of its own, since the hub puts one server in each zone.
`HUB_FILE_RESTART_NATS_IMAGE` names another image of nats-server, by digest.

The driver is `TestHubFileOnKubernetes` in `packages/envoy/infra/gcp/clusteredhub_file_kind_test.go`.
No CI job runs it: Bazel only compiles it, as `//packages/envoy/infra/gcp:gcp_hubkind_binary`, which `gcp_hubkind_build_test` builds.
Each deploy runs a preview first, and leaves the StatefulSet with one volume for the file.
Each step compares what `cat` prints in each pod with what `infra/hubfile` finds, and reads the server's start time, its last reload and its accounts from `/varz` and `/accountz`.
The first roll is the first change of the StatefulSet since its creation.

| step | what it holds |
| :--- | :--- |
| a hub without accounts reloads a changed file | the control: the config reloader works on this cluster, and no server restarts |
| the first roll is held after one server | the two held servers neither restart nor reload, and keep their accounts; `<release>-config` is as it was; `dropSharedAuthConf` is refused, also with the key `layout` of the new file, and changes nothing |
| each server that restarts in the held first roll keeps its file | the container of each server is killed, and then its pod is deleted |
| the way back from the middle of the first roll | only the server that had the new file restarts |
| the first roll | all three servers run the file with accounts |
| the old place loses the file after the comparison | refused without the key `layout`, and taken with it; no server restarts for it, and a deleted pod starts again |
| a later roll is held after one server | as in the first roll, from one file with accounts to another, and with another `nats.conf` |
| the way back from the middle of a later roll | only the server that had the new file restarts |
| a held roll is let go | the held servers restart with the new file, and the server that has it does not |
| back to a file whose object is gone, and forward again | each by an ordinary deploy |
| a renewed certificate reaches each server by the reloader | the Secret of the WebSocket listener gets another certificate; each server then presents it, and none restarts |
| the way back to a file without accounts | `<release>-config` has the file again, and each server runs it |
| a new hub that began with accounts goes back before anything updates it | the preview and the update pass, where the provider still creates and previews under two field managers, and each server then runs the file of its deploy |

The driver writes the key `layout` itself.
The comparison that writes it has its own tests, `packages/envoy/natsproof`.
