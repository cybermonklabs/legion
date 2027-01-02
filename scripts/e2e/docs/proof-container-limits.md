# proof_container_limits.py

Run the skew database test, the first-message test in kind, and the worker image preflight from one clean checkout.
The runner prints JSON records with the commit, the test names, the image identities, and the Docker resource settings it observed.
The host-records preflight selects both Pi and Claude and stops before cluster creation.

## Live run

Use an isolated Linux amd64 host with a Docker socket, bridge access from the host, and a filesystem visible to Docker for bind mounts.
The kind rig also needs Docker support for privileged containers.
Run the observer with Python 3.11 or later.
Install the tools and checkout dependencies listed in [first-message-pod-kind.md](first-message-pod-kind.md) and [host-records-pod-kind.md](host-records-pod-kind.md).
Put scratch space outside the checkout.

Build the worker with the repository's [test image workflow](host-records-pod-kind.md#candidate-image) from the full proof commit.
Use the manifest digest the workflow reports and make it readable from the Docker host and the kind node.
Use full commit IDs for the daemon test and the Dispatch server it starts.

```sh
PYTHONDONTWRITEBYTECODE=1 python3 scripts/e2e/proof_container_limits.py \
  --commit "$proof_commit" --daemon-ref "$daemon_commit" --dispatch-ref "$dispatch_commit" \
  --docker-host "$isolated_docker_socket" --image "$worker_image_at_digest"
```

Use `--phase skew` to run the PostgreSQL arms without a worker image, `--phase preflight` for the image reads, or `--phase first-message` for the kind arms.
For a split build, pass `--skew-helper` for `skew-postgres` built at the proof commit, and pass the pinned artifacts together via `--skew-test-binary` and `--skew-dispatch-dir`.
The latter directory holds `dispatch` built with `-tags testhooks` from the selected Dispatch commit.
Keep `daemon.commit` and `SHA256SUMS` from the build beside the daemon test binary.
The runner checks the recorded commit and the binary's SHA-256 before using it.

The Docker observer inspects the short-lived containers between creation and start, then checks that their IDs disappeared.
The first-message arms plant a file with a different owner, check that the cleanup container changes its owner, and check that the enclosing script removes the scratch directory and its credential files.
The second kind arm substitutes a failing driver invocation after the real cluster and database have started.
The positive skew arm needs a named test with a terminal result, a real PostgreSQL query, and write-ahead log activity from the test.
The empty-selector arm checks the script's refusal and cleanup.

## Stand-ins

```sh
PYTHONDONTWRITEBYTECODE=1 python3 scripts/e2e/proof_container_limits.py --controls-only
```

This runs the shell guards and the observer's synthetic controls without starting Docker containers.
The historical control reads source from a pinned Git commit, so make its objects available in the checkout.
Run individual observer controls by name with `python3 scripts/e2e/proof_container_limits_test.py ProofControls.<method>`.
