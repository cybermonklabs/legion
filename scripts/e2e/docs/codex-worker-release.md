# Native Codex worker replacement

Run this check on one isolated implementation issue that uses `worker_backends: {implementer: codex}`.
Use a microVM placement with `runtime.kubernetes.sandbox.microvm.keep_volume: true`.
Set `LEGION_CHECK_CONFIG` to that daemon's configuration and `LEGION_CHECK_OPERATOR_TOKEN_FILE` to the operator credential file used by `legion claims list`.
Use the claim token reported for the isolated issue's implementer.
Set `image_digest` from the candidate build's platform-specific digest before inspecting the pod.

1. Deliver a prompt asking for an exact, random 16-character or longer nonce as the entire final response. Wait for the worker to finish the turn and take the first snapshot with that nonce.
2. Use the controller's `replace_pod` action on the issue when it becomes eligible for replacement. Wait for the new worker to register. Deliver a second prompt with a different nonce and take the second snapshot after it completes.
3. Compare the snapshots. For an in-place process restart, use `compare-in-place`. For an explicit fresh session, use `compare-fresh`.

```bash
scripts/e2e/codex-worker-release.sh snapshot "$context" "$namespace" "$issue" "$first_pod" "$claim" "$first_nonce" "$image_digest" > "$evidence/before.json"
scripts/e2e/codex-worker-release.sh snapshot "$context" "$namespace" "$issue" "$new_pod" "$claim" "$second_nonce" "$image_digest" > "$evidence/after.json"
scripts/e2e/codex-worker-release.sh compare "$evidence/before.json" "$evidence/after.json"
```

Each snapshot checks the issue claim and pod identity with the daemon, verifies the candidate image digest, and reads the kept volume mounted at `/legion`.
The rollout must match the daemon's recorded thread and contain the nonce as an assistant response.
`compare` requires a different pod and later launch generation on the same volume, thread, rollout and CLI version.
For the failing control, compare the first snapshot with itself and require the pod replacement refusal.
Run another snapshot on the unchanged pod with a different valid digest and require the image check to fail.

Keep the snapshot files with the isolated run's evidence.
