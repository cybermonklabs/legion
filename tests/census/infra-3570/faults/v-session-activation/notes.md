- The four faults of this check (1 omit one required deployment, 2 admit an unproven caller, 3 change settings after a failed preflight, 4 report a missing outcome as successful) are patches of theorem-labs/agent-infra, whose test .github/scripts/legion-proven-sessions_test.sh (pull request 15525, not merged) proves this check. Each patch turned that test red at its assertion, and the test passed again without it. The independent tester of that pull request takes them as its controls, so this map has no rows for them, and this repository runs no job for this check.

- Since 2027-01-02T11:09:39Z the map has rows for these four faults: the test ran in hosted build Jobs (manager theorem-multikueue, namespace builds, worker theorem-us-central1) at theorem-labs/agent-infra 74b7be72e570296caf118cd310af039c925e1b22, with the pinned pi-dispatch 4.0.0 CLI that the Bazel target passes (`--dispatch-tarball`). Run id vsa-74b7be72-20270102T1027Z. Input gs://theorem-build-io/in/infra/vsa-74b7be72-20270102T1027Z/input.tar.gz#1798885667151166 (sha256 4954d784f2b86d96ae94e88f1f9edd9aecbe3532d9d417183554cda52ef2c42a). Fault archive sha256 640719cc44bcdc72ca6eea252236fa7625851ea7b158cf902e410e33eec3e77e.

- Clean, Job infra-vsa-clean-tl8kg: exit 0, 15 PASS. gs://theorem-build-io/out/infra/vsa-74b7be72-20270102T1027Z/clean/infra-vsa-clean-tl8kg-226gm/test.log#1798885923788503, sha256 c6b4df31104d87b15a9cca75ecf7274255fff846519a010cb825dd12a70a5215 (observed/74b7be72/clean.txt; the fault logs are observed/74b7be72/1.txt-4.txt).

- Fault 1, Job infra-vsa-f1-bcf8w: exit 1 at line 192, 0 PASS. .../f1/infra-vsa-f1-bcf8w-skvkj/test.log#1798885997472889, sha256 db1397ffb57b7a7b621dbb7c285b242ddc073756f8ca7446bdb3895eb24a0b62.

- Fault 2, Job infra-vsa-f2-nnbl2: exit 1 at line 630, 10 PASS. .../f2/infra-vsa-f2-nnbl2-zgs8g/test.log#1798886029832138, sha256 635b9bde5b96ad1bdbf4aeea767ab443e0af8991fbe82bd78bd25fbcec124db5.

- Fault 3, Job infra-vsa-f3-btzdn: exit 1 at line 186 called from line 534, 7 PASS. .../f3/infra-vsa-f3-btzdn-rcswt/test.log#1798886069790084, sha256 b0252cd467db0a2f19ad36c82cdc056c79a8fcda41e6378ad74770814b1fc722.

- Fault 4, Job infra-vsa-f4-hnhtr: exit 1 at line 760, 13 PASS. .../f4/infra-vsa-f4-hnhtr-45k4x/test.log#1798886029394008, sha256 cbf20ec7a42dcb640e434e6d235865fa9b188981c550468dd532b97dc15d136f. This fault changes .github/workflows/envoy.yaml, not legion/proven-sessions.sh.

- Where each part of the check is shown, as lines of .github/scripts/legion-proven-sessions_test.sh at 74b7be72:
  1. Exact fleet read, parked and active daemons, and a missing daemon with no Dispatch call: :190-198 and :200-245.
  2. The real CLI against a scripted loopback authority, with the actor session, malformed identities and 4xx refusals: :436-526. A real Dispatch against an unproven session is not yet covered at this commit.
  3. Wrong Dispatch, positive or unreadable shared-token counts, failed setup, a lost reply and a retry, each with no write: :528-633.
  4. The recorder without its tool and the report step: :635-718 and :758-768.
  5. Controls: rows 1-4 of v-session-activation.tsv and 1.patch-4.patch.
