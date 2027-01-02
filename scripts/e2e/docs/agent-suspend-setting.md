# agent-suspend-setting.ts

- `agent-suspend-setting.ts`

  prints, for each project that it is given, whether the project's daemon can suspend a pod.
  Needs `kubectl` with get of the Deployments and ConfigMaps in the namespace of the daemons.

```sh
bun scripts/e2e/agent-suspend-setting.ts --context CONTEXT --namespace NAMESPACE PROJECT...
bun scripts/e2e/agent-suspend-setting.ts --self-test
```

The check `c-frozen-pod` wants a run with a suspended pod only where a production daemon can suspend one.
This program answers that for the day on which it runs, so run it again when the check is closed.

It finds the daemon of a project by the `project` in the `legion.yaml` that a Deployment mounts at `/etc/legion-config`.
It reads the ConfigMap, so it also shows a change with which the daemon has not started yet.

A suspended pod keeps its processes and their memory while nothing runs in it.
Only the runtime `actors` can suspend a pod in this way.
The runtime `kubernetes` cannot: where it suspends the Sandbox of an issue, the pod is deleted, and a new pod starts later on the same disk.
The runtime `tmux` has no pods.

It exits 0 when no daemon can suspend a pod, and 1 when one can, so that the run with a suspended pod is needed.
It exits 2 when a project has no daemon or more than one, when a daemon has a runtime that the program does not know, or when it cannot read the cluster.
