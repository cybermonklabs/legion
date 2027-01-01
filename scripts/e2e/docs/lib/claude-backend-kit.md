# lib/claude-backend-kit.sh

Builds the Go programs that [`claude-backend-tmux.sh`](../claude-backend-tmux.md#claude-backend-tmuxsh) runs into one directory, its kit, so that a machine without Go, or one too loaded to build, can run the rig with `--kit DIR`.

```sh
bash scripts/e2e/lib/claude-backend-kit.sh DIR
```

It builds `legion` and `legiond` from `packages/daemon`, `envoy-listener`, `envoy-dispatch` (with the tag `testhooks`), `loopbackhost`, which claims the loopback address of the rig's NATS, and `fixturebuckets` from `packages/envoy`, and the `nats-server` that `packages/envoy/go.mod` pins (`lib/nats-server.sh`'s `build_nats_server`).
The rig without `--kit` calls it on its own scratch directory.

A kit counts only for the Go source it was built from.
With `--kit DIR` the rig copies the seven programs and fails where one is missing, where the checkout's Go source (`go.work`, `go.work.sum`, `packages/daemon`, `packages/envoy`, `bazel/go`) has a change that no commit holds, or where `go version -m` of `legion`, `legiond`, `envoy-listener` or `envoy-dispatch` names no commit, a modified tree, or a commit whose Go source differs from the checkout's.
So build the kit from a commit, and run the rig from a checkout of a commit with the same Go source.
