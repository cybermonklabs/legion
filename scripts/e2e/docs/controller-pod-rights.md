# controller-pod-rights.sh

- `controller-pod-rights.sh`

  on a throwaway kind cluster at Kubernetes 1.36 with Agent Sandbox v1.0.3 and no gVisor, run as a GitHub-hosted proof on a dispatch alone, that a project's controller pod execs into and deletes the Sandboxes of its own project's pods, and that neither its issue pods, which share its ServiceAccount, nor the controller against another project's, can
  — each request made by a kubectl inside a pod, on that pod's own projected token

```sh
CONTROLLER_POD_RIGHTS_EVIDENCE_DIR=<dir> bash scripts/e2e/controller-pod-rights.sh     # → "controller pod rights kind e2e: PASS in <n>s", exit 0
gh workflow run e2e.yaml -R cybermonklabs/legion --ref <branch> -f script=controller-pod-rights     # the same, on a GitHub-hosted runner
```

The grants are copies, in `scripts/e2e/testdata/controller-pod-rights/`, of what the deployment renders, each file's first line naming its source:
the ClusterRole and ClusterRoleBinding `prod-read`, the pod read every worker account holds, which `kubectl exec` needs for its GET of the pod;
the Role and RoleBinding `legion-infra-controller`, the exec into pods and the delete of Sandboxes in the `legion` namespace for `legion/legion-infra-worker`;
and the ValidatingAdmissionPolicies `legion-controller-pod-exec` and `legion-controller-pod-sandbox-deletes` with their bindings, which admit those requests only from the pod `legion-<key>-controller`, by the user extra `authentication.kubernetes.io/pod-name` a bound pod token carries, and only against a pod or Sandbox named `legion-<key>-…`.
The run applies the files that `testdata/controller-pod-rights/manifests` lists, in its order, or the list the file `CONTROLLER_POD_RIGHTS_MANIFESTS` names.
A list that drops the fence or the Role is a negative control, and its run must fail: with no fence the issue pod is served, and with no Role RBAC refuses the controller.

Runs on an amd64 (x86_64) Linux host only, with `docker`, `kubectl`, `jq`, `curl` and `sha256sum`;
it always installs kind v0.33.0 by sha256 ([`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)'s `kind_sandbox_install_kind`) and makes the cluster on `kindest/node:v1.36.4` as `.github/ci-images.yaml` copies it by digest, not on the lib's 1.37 default.
Its cluster is the lib's, `legion-controller-rights-<pid>`, deleted on any exit.
`.github/e2e-scripts.json` lists it as a hosted proof, `dispatch_only`: the nightly on `main` would prove nothing the copies' last run did not.

Each pod runs busybox from the ci package with kubectl v1.36.4, fetched by sha256 and mounted from the node, on its ServiceAccount's default projected token.
Each assertion is that kubectl in one pod, started by a `kubectl exec` of the harness as the cluster's admin, so the request inside carries the pod's own token and no impersonation; the inner kubectl's exit status is its output's last line, and a row whose output lacks it ran nothing and fails.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | the tools, and the list's files, each kept with its sha256 and first line in `manifests.txt` |
| `cluster`, `agent-sandbox`, `kubectl` | the lib's cluster on the 1.36 node image, Agent Sandbox, and the pinned kubectl on the node; the versions go to `versions.txt` |
| `accounts` | ServiceAccounts `legion-infra-worker`, `legion-bet-worker` and `legion-sentinel-worker`, the last with a Role of the harness's own to read pods, exec and delete Sandboxes, so only a policy refuses it |
| `manifests` | each listed copy, applied |
| `pods` | `legion-infra-controller` and `legion-infra-infra-1` as `legion-infra-worker`, `legion-bet-bet-1` as `legion-bet-worker` and `legion-sentinel-probe` as `legion-sentinel-worker`, Ready |
| `sandboxes` | `legion-infra-infra-2` and `legion-bet-bet-2`, Suspended |
| `fence` | with the fence listed: each policy's status names its generation's type check, and the sentinel pod's exec and dry-run delete are refused by name by each policy; without it: no `legion-controller-pod-*` policy exists |
| `assertions` | the eight rows below, each one `PASS <id>: …` or `FAIL <id>: …` line, every row run; the check fails on any FAIL or on another count of rows |

| row | the pod | the request | passes when |
| :--- | :--- | :--- | :--- |
| `whoami-controller`, `whoami-issue` | `legion-infra-controller`, `legion-infra-infra-1` | `kubectl auth whoami -o json` | it names `system:serviceaccount:legion:legion-infra-worker` with that pod's name, alone, as `authentication.kubernetes.io/pod-name` |
| `a1` | `legion-infra-controller` | exec into `legion-infra-infra-1` | served: exit 0, printing `reached legion-infra-infra-1` |
| `a2` | `legion-infra-controller` | `--dry-run=server` delete of Sandbox `legion-infra-infra-2` | served: exit 0, printing kubectl's dry-run line |
| `b1` | `legion-infra-controller` | exec into `legion-bet-bet-1` | refused, naming `ValidatingAdmissionPolicy 'legion-controller-pod-exec'` |
| `b2` | `legion-infra-controller` | delete of Sandbox `legion-bet-bet-2` | refused, naming `ValidatingAdmissionPolicy 'legion-controller-pod-sandbox-deletes'` |
| `c1` | `legion-infra-infra-1` | exec into `legion-infra-controller` | refused, naming `ValidatingAdmissionPolicy 'legion-controller-pod-exec'` |
| `c2` | `legion-infra-infra-1` | delete of Sandbox `legion-infra-infra-2` | refused, naming `ValidatingAdmissionPolicy 'legion-controller-pod-sandbox-deletes'` |

`CONTROLLER_POD_RIGHTS_EVIDENCE_DIR`, which must be set, keeps the transcript, `manifests.txt`, `versions.txt`, `assertions.txt`, each row's whole kubectl output as `<row>.out`, each `whoami-<pod>.json` and, on a failure, what the cluster held.
