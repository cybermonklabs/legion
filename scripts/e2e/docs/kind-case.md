# kind-case.sh

Runs one case of the agents' checks on a copy of the whole system that the script makes for itself and removes again.

```sh
scripts/e2e/kind-case.sh --program omp --case frozen-pod --run paused
```

It is for the cases that need real pods: a sandbox that is frozen as a whole, a node that does not report, a pod that cannot start.
`agent-system.ts` runs the same system without Docker and is faster, but its pods are processes of one machine.

## What is real

- The daemon of this checkout runs as a Deployment in a kind cluster, with Agent Sandbox's controller and gVisor.
  Its controller and the pods of the issues run as in production: the launcher, the agent program, a volume for each issue.

- The secrets broker of this checkout runs in the cluster, and each pod signs in at it with the token of its own service account.

- Each agent's pod holds a Kubernetes token, and its account may run commands in the pods of the namespace, as the deployments give it: `legion controller exec` needs both.

- Dispatch, the listener, NATS and PostgreSQL run beside the cluster on the same machine, started by [`agent-system.ts`](../agent-system.ts) with `--services-only`.

- GitHub is [`lib/github-standin.ts`](./lib/github-standin.md): git, `gh` and the daemon reach it under GitHub's own names, since the cluster's DNS and the image's certificates say so.

- The model is scripted ([`lib/scripted-model.ts`](../lib/scripted-model.ts)), so each result line says `scripted-model`.
  The list of steps is `SCRIPT-steps/RUN-PROGRAM.json`, or the `.model.json` beside the case's text.

- The pass-through of [`agent-staging.ts`](./agent-staging.md) stands between the pods and every service, as on staging, so that a case can cut or delay one of them.

## The image

The newest commits have no worker image, so the script takes the image of the newest ancestor that has one.
It adds one layer with every program of this checkout at `/opt/legion` ([`lib/kind-layer.sh`](../lib/kind-layer.sh)) and gives that layer to the node.

## gVisor or a microVM

With `--runtime gvisor` the pods of the controller and of the issues run in gVisor.
With `--runtime microvm` they run in microVMs of Kata Containers with Cloud Hypervisor ([`lib/kind-microvm.sh`](./lib/kind-microvm.md)), and the machine needs KVM.
Without the option, the runs `microvm-*` get microVMs and every other run gets gVisor.
The daemon then has `runtime.kubernetes.sandbox` with the type `microvm`, a compute class, a runtime class and a storage class.
It has no `metadata`, because only Google's token service can answer that.

## Which case

The script finds the case, its run and its text in `agent-*.runs`, where the first word `alone` or `kind` says that the case must have the system for itself.
`--case up` runs no case: one issue starts, and its implementer must read its task from Dispatch and hold a command.

`--patch FILE` builds the system with a patch of `controls/`, for a control that must fail.
The case's own script comes from the checkout without the patch.

The silent-node runs get a second node that only agents use, since the daemon's own node must keep its connection.
`disk-sizes` gets a file system of 12 GiB for the volumes, and 6 GiB of memory for the issue pod.
Its large path has 333334 directories of 60 links each: about the 20 million links of the default, in a third of the directories, since under gVisor the pod's memory holds the directories that the run writes.
`six-saves-fail` gets 6 GiB of memory for each issue pod, which holds an architect and three implementers.
The architect runs by `acp_roles` in `architect-fails` and `child-architect-fails`, and the implementer in every run.

## The result

The last line is `CASE[:RUN] PROGRAM PASS|FAIL|UNKNOWN scripted-model REASON`, and the script exits 0, 1 or 2.
UNKNOWN is a system that did not start or a case that could not read what it needs; it is never a pass.
`KIND_CASE_EVIDENCE_DIR` names a directory for the logs of every part, the scripted model's requests, GitHub's requests and the case's own directory.

[`agent-kind-cases.yaml`](../../../.github/workflows/agent-kind-cases.yaml) runs a list of cases at once, each on a hosted runner of its own.
It needs 4 CPUs, 16 GB of memory and about 30 GB of disk, Docker and `sudo`.
