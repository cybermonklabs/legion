# controller-exec-kind.sh

Run `bash scripts/e2e/controller-exec-kind.sh` on a Linux amd64 host with Docker, kubectl and the repository's Go toolchain.
The script uses the [pinned kind harness](lib/kind-sandbox.md) to start a throwaway cluster.
Set `LEGION_E2E_LEGION_BINARY` to a built Linux amd64 binary to test a specific build.

The fixture grants the controller service account `get` and `create` on the named issue pod's `pods/exec` subresource.
It confirms that `kubectl exec` fails when the account cannot read the pod.
The Legion command streams input and both outputs, returns the remote exit status, reports a refusal for a foreign pod, and closes an active stream on `SIGTERM`.
