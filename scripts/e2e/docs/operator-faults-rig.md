# operator-faults-rig.sh

Run this proof in a Linux build Job with the inputs in [the live rig guide](lib/live-rig.md#checkout-service-builds).
Use the real Oh My Pi binary for `LEGION_OMP_PATH` and a scratch PostgreSQL server on loopback for `LEGION_TEST_PG_DSN`.
The run builds the checkout's daemon, `legion` command, Envoy listener and Dispatch server.
Set `OPERATOR_FAULTS_PUBSUB_EMULATOR_HOST` to the Pub/Sub emulator's numeric loopback address and port, such as `127.0.0.1:8085`.
An emulator sidecar can run `gcloud beta emulators pubsub start --project=operator-rig --host-port=127.0.0.1:8085`.
The driver uses the emulator's HTTP application programming interface with authentication disabled.
It needs no Google or model credentials and makes no calls to a live Kubernetes cluster.

Run the five controls first, each with its own evidence directory.
Then run the unmodified checkout.

```sh
bun install --frozen-lockfile
bash scripts/e2e/operator-faults-rig.sh --control give-up
bash scripts/e2e/operator-faults-rig.sh --control watched-workflow
bash scripts/e2e/operator-faults-rig.sh --control release-consent
bash scripts/e2e/operator-faults-rig.sh --control issue-post
bash scripts/e2e/operator-faults-rig.sh --control operator-route
bash scripts/e2e/operator-faults-rig.sh
```

The public fixture configures its emulator topic.
The private fixture configures no alert topic, as a private deployment does.
The daemons share one scratch PostgreSQL database clone.
Each daemon reads the rows for its own project.
Both fixtures use the same scratch Dispatch, Envoy listener and JetStream server.
The driver checks that no controller is registered in Legion, Envoy or Dispatch before and after it drives the faults.

- The driver sends a malformed Dispatch notification through JetStream.
  The daemon records the terminal give-up.
  `legion state --json` lists the fault on the project key with its count and the details of the give-up.

- The driver sends a failed run of a watched workflow through JetStream.
  The fault lists the workflow, the failure and the run link on the project key.
  The public daemon publishes the same run link to the emulator.
  The driver pulls and acknowledges that message.
  The private daemon reports no recipient and acknowledges the failed run.
  The driver checks both emulator subscriptions for unexpected messages after each run.
  A probe sent to the private subscription's topic before either run shows that the subscription can receive a publication.

- A test pod has no running roles and its workspace reader cannot read the disk.
  The daemon's idle release pass checks the workspace and keeps the pod without consent.
  `legion state --json` names the issue, pod, reader evidence and the consent procedure.
  Dispatch's issue message list contains the daemon's message with the fault's reason.

The public operator holds its role before the faults occur.
The driver discards one successful publish response after Envoy stores the notice.
It restarts the daemon, then checks that the retry did not store another copy for that holder.
The private project first has no operator. The driver sees the three pending notices in `legion state --json`.
It restarts that daemon before the operator claims the role.
Both operators receive all three faults with their evidence, and the pending counts return to zero.
Another restart must not send the settled notices again.

The driver seeds the pod's issue and ended claim, not the release observation or any fault.
Each control builds from a separate scratch copy.
The `give-up`, `watched-workflow` and `release-consent` controls remove one fault write.
The other two faults and both projects' producer checks must still pass.
The `issue-post` control keeps all faults and suppresses only the Dispatch message on each pod's issue.
The `operator-route` control keeps all fault records and issue messages but removes the role publish.
All six deliveries must be absent.
A build failure, fixture failure or missing output of the wrong kind does not pass a control.

`OPERATOR_FAULTS_EVIDENCE_DIR`, if set, names a fresh directory for one run.
Otherwise the script creates one and prints its path.
It holds the source base and command, binary build information, proof log, complete state responses, release observations, issue messages and alert evidence.
A control also saves `mutation.diff` and `control-verdict.txt`.
The unmodified run prints `operator faults e2e: PASS` only after the driver passes and the rig stops.
