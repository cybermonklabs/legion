# Native Codex worker replacement

Run this check on one isolated implementation issue that uses `worker_backends: {implementer: codex}`.
Use a microVM placement with `runtime.kubernetes.sandbox.microvm.keep_volume: true`.
Set `LEGION_CHECK_CONFIG` to that daemon's configuration and `LEGION_CHECK_OPERATOR_TOKEN_FILE` to the operator credential file used by `legion claims list`.
Use the claim token reported for the isolated issue's implementer.
Set `image_digest` from the candidate build's platform-specific digest before inspecting the pod.

1. In the isolated worker, copy the partial Lean check to `$LEGION_CODEX_WORK_DIR/Check.lean` and set the file's mode to `0600`.
   Keep that file outside the checkout and finish a turn with an exact random nonce of at least 16 characters.
   Record the current claim generation and take the first snapshot.

2. Use a controlled process interruption on this isolated claim and retry with the same session.
   For pod replacement, use the controller's `replace_pod` action only after the normal replacement gate permits it.
   Preserve the test edit and record the interruption or replacement result with the evidence.

3. Wait for the new generation to register.
   Ask it to read the test file and finish a turn with a different nonce.
   Take the second snapshot using the new generation and the same edit path.
   Use `compare-in-place` for an in-place restart or `compare-fresh` for an explicit fresh session.

```bash
scripts/e2e/codex-worker-release.sh snapshot "$context" "$namespace" "$issue" "$first_pod" "$claim" "$first_nonce" "$image_digest" "$first_generation" "$edit_file" > "$evidence/before.json"
scripts/e2e/codex-worker-release.sh snapshot "$context" "$namespace" "$issue" "$new_pod" "$claim" "$second_nonce" "$image_digest" "$new_generation" "$edit_file" > "$evidence/after.json"
scripts/e2e/codex-worker-release.sh compare "$evidence/before.json" "$evidence/after.json"
```

Each snapshot checks the issue claim and pod identity with the daemon, verifies the candidate image digest, and reads the kept volume mounted at `/legion`.
The rollout must match the daemon's recorded thread and contain the nonce as an assistant response.
The snapshot checks that `Check.lean` is the private worker-owned file on the issue mount and records its size and SHA-256.
The same directory survives a launch or pod generation change.
`compare` requires a different pod and later launch generation on the same volume, thread, rollout and CLI version.
For the failing control, compare the first snapshot with itself and require the pod replacement refusal.
Run another snapshot on the unchanged pod with a different valid digest and require the image check to fail.
Try taking the second snapshot with `first_generation` and require a stale-generation refusal before any container read.

Keep the snapshot files with the isolated run's evidence.
