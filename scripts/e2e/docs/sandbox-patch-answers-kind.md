# sandbox-patch-answers-kind.sh

- `sandbox-patch-answers-kind.sh`

  on a throwaway kind cluster with Agent Sandbox v1.0.3 and no gVisor, run as a GitHub-hosted capture on a dispatch alone, the API server's answers to the writes of the daemon's gateway-class mark on a Suspended Sandbox
  — its stored form, three failed `test`s of a JSON patch, an admission denial, an RBAC refusal, a missing and a held name, and API Priority and Fairness's 429 — which the daemon's tests read from `packages/daemon/internal/runtime/sandbox/testdata/patch-answers/`

```sh
SANDBOX_PATCH_ANSWERS_EVIDENCE_DIR=<dir> bash scripts/e2e/sandbox-patch-answers-kind.sh     # → "sandbox patch answers kind e2e: PASS in <n>s", exit 0
gh workflow run e2e.yaml -R cybermonklabs/legion --ref <branch> -f script=sandbox-patch-answers-kind     # the same, on a GitHub-hosted runner
```

A capture rather than a proof: Kubernetes' answers to the writes of the daemon's gateway-class mark, which the daemon's mark-write tests read from `packages/daemon/internal/runtime/sandbox/testdata/patch-answers/`, whose `README.md` names each file, the answers' shape and the run that captured them.
Runs on an amd64 (x86_64) Linux host only, with `docker`, `kubectl`, `jq` and `curl` 7.68 or later;
it always installs kind v0.33.0 by sha256 and makes the cluster on that release's node image as `.github/ci-images.yaml` copies it by digest ([`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)'s `kind_sandbox_install_kind`), with Agent Sandbox v1.0.3 and no gVisor, since its one Sandbox stays Suspended and no pod runs.
Its cluster is the lib's, `legion-patch-answers-<pid>`, deleted on any exit with every `kubectl proxy` the run starts.
`.github/e2e-scripts.json` lists it as a hosted proof, `dispatch_only`: a person runs it when the answers must be refreshed, and the `e2e` label and the nightly would gain nothing from it.

Each request goes with curl through a `kubectl proxy` on a port the kernel picks.
`forbidden` and `too-many-requests` send theirs through a proxy that impersonates their ServiceAccount (`kubectl --as`), so RBAC and API Priority and Fairness judge that account, with a ServiceAccount's groups, as they would its own token.

| check | what it holds |
| :--- | :--- |
| `prerequisites`, `cluster`, `agent-sandbox` | the tools, kind and its node image, the lib's cluster, and Agent Sandbox, whose versions and the kubelet's go to `versions.txt` |
| `create` | the ServiceAccounts `legion/no-grant` and `legion/apf-limited`, and a POST of `root-marked-sandbox.json`, answered 201 |
| `stored-template` | a GET of the Sandbox, answered 200, Suspended and marked `high` at counter `"1"` |
| `test-failed-seq`, `test-failed-uid`, `test-failed-resourceversion` | a JSON patch whose first op tests the counter at `"0"`, the uid at another, or the resourceVersion at the one read before a write of the Sandbox's own metadata, answered 422 |
| `admission-denied` | the removal of the label and the counter, whose tests of the uid and the counter hold, answered 422 with a message naming a `ValidatingAdmissionPolicy` that, with its binding, refuses any change of the label; a dry run of the removal, refused, shows the policy in force first, and the policy and its binding are deleted after |
| `forbidden` | that removal as `legion/no-grant`, which `kubectl auth can-i` says may not patch a Sandbox, answered 403 |
| `not-found` | that removal of a Sandbox name a GET answers 404, answered 404 |
| `already-exists` | the POST again, answered 409 `AlreadyExists` |
| `too-many-requests` | a GET as `legion/apf-limited`, which may read Sandboxes, answered 429 with a `Retry-After` and naming the priority level a FlowSchema of precedence 50 sends the account to (Limited, rejecting, with zero nominal shares and none lent or borrowed); the GETs go in bursts of 100 at once, since a lone one may be seated, the level takes one share where ten bursts at zero meet no 429, and its objects are deleted after |
| `suspended` | the Sandbox is still Suspended and marked, and the `legion` namespace holds no pod |

Before each refused write the check reads the Sandbox and fails unless it is the run's, marked `high` at counter `"1"`, and after it fails unless the Sandbox's uid, generation and spec are as they were.
`SANDBOX_PATCH_ANSWERS_EVIDENCE_DIR`, which must be set, keeps each answer as `<check>.json`, `root-marked-sandbox.json`, `versions.txt`, the transcript and, on a failure, what the cluster held.
