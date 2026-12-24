# own-worktree-kind.sh

This proof launches scripted implementers, testers, and reviewers through Legion's Sandbox runtime in real Agent Sandbox pods under gVisor.
It uses a local HTTPS Git origin and a scratch Dispatch with PostgreSQL and NATS JetStream.
No model, production repository, or production credential is used.

```sh
bash scripts/e2e/own-worktree-kind.sh --unit
gh workflow run e2e.yaml --repo cybermonklabs/legion --ref <branch> -f script=own-worktree-kind
```

The first command tests the judge and trace parser with synthetic inputs. The second runs the proof at the dispatched branch's head. The workflow builds that head's worker image before running the script. The script verifies the image's source revision from the kind node. A local live run needs an amd64 Linux host with Docker, Go, Git, a C compiler, Python 3, kubectl, curl, jq, zstd, and tar with `--zstd`, and the head worker image published or supplied by digest in `LEGION_E2E_IMAGE`.

## Shared workspace and controls

Task A leaves both placement keys unset. The implementer records a branch, modifies a tracked file, and writes a heartbeat in the checkout while its tester and reviewer start. The driver reads the agents' own working directories and the pod identifiers that Kubernetes gives them. It checks their concurrent writes and repeats the attach while a background job writes in the implementer's directory. Task B names a separate copy in the issue pod. Task D names a separate pod. The evidence includes the arguments and exit code from the issue pod's `legion workspace-init provision`.

A stream relay records start requests, replies, and workspace probes exchanged by the actual Sandbox runtime and launcher. A fixture-mounted Git executable delegates to the image's Git with its native Trace2 event stream enabled. The judge requires a real start and corresponding reply, and a complete trace containing a Git fetch, for each shared attach. It rejects checkout, branch change, and status commands on that path even when the observed directories still match.

| Control | Required rejection |
| :--- | :--- |
| Give A's tester a copy key | The tester no longer shares the implementer's directory. |
| Let the implementer finish its foreground writes before the attach | The implementer and the two attesters do not overlap. |
| Let the background job finish before the repeated attach | The repeated attach does not overlap the background writer. |
| Reset the edited file, or switch the branch, before attaching | The corresponding before-and-after observation changes. |
| Omit B's copy key or D's pod key, in separate runs | The directory or pod placement is wrong. |
| Run Git checkout during launcher preparation, without changing the tracked edit or branch | The Trace2 parser detects the checkout. |
| Request a workspace read and issue Git status in the sandbox during the attach window | The trace detects the workspace read and status. |

The controls run before the positive workspace arm. A control must fail its intended assertion and pass the other assertions. Absent, truncated, or unmatched evidence is `UNKNOWN`, not a control pass.

## Exact checkout in a reused pod

For the unrelated-ref row, the driver fetches a real commit into the pod's clone and verifies that the requested ref does not contain it. An architect requests that commit from the unrelated ref's sibling, `main`, through Dispatch. The Sandbox runtime must reuse the same pod and refuse the launch before a worker starts. The same request and attempt must appear as `failed/checkout_mismatch` in the architect's Dispatch event stream. The driver's supervisor uses Legion's actual session-fact writer; the fixture supplies the admitted issue and starting attempt.

For repository drift, the driver first observes a live worker and its clone's origin in the wrong repository's pod. It then requests the other repository for the same issue and checks the replacement worker's pod identifier, Git origin, and init-container status. The old pod identifier must no longer be present.

## Evidence

`OWN_WORKTREE_KIND_EVIDENCE_DIR` holds the source revision, image metadata, driver and service logs, Kubernetes pod records, and the JSON observations for each arm. If the variable is unset, the script creates and prints a private directory. On failure, it also saves cluster diagnostics before removing the cluster.
