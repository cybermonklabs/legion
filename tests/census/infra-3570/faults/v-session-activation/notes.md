- The four faults of this check (1 omit one required deployment, 2 admit an unproven caller, 3 change settings after a failed preflight, 4 report a missing outcome as successful) are patches of theorem-labs/agent-infra, whose test .github/scripts/legion-proven-sessions_test.sh (pull request 15525, not merged) proves this check. Each patch turned that test red at its assertion, and the test passed again without it. The independent tester of that pull request takes them as its controls, so this map has no rows for them, and this repository runs no job for this check.

- Since 2027-01-02T11:09:39Z the map has rows for these four faults: the test ran in hosted build Jobs (manager theorem-multikueue, namespace builds, worker theorem-us-central1) at theorem-labs/agent-infra 74b7be72e570296caf118cd310af039c925e1b22, with the pinned pi-dispatch 4.0.0 CLI that the Bazel target passes (`--dispatch-tarball`). Run id vsa-74b7be72-20270102T1027Z. Input gs://theorem-build-io/in/infra/vsa-74b7be72-20270102T1027Z/input.tar.gz#1798885667151166 (sha256 4954d784f2b86d96ae94e88f1f9edd9aecbe3532d9d417183554cda52ef2c42a). Fault archive sha256 640719cc44bcdc72ca6eea252236fa7625851ea7b158cf902e410e33eec3e77e.

- Clean, Job infra-vsa-clean-tl8kg: exit 0, 15 PASS. gs://theorem-build-io/out/infra/vsa-74b7be72-20270102T1027Z/clean/infra-vsa-clean-tl8kg-226gm/test.log#1798885923788503, sha256 c6b4df31104d87b15a9cca75ecf7274255fff846519a010cb825dd12a70a5215 (observed/74b7be72/clean.txt; the fault logs are observed/74b7be72/1.txt-4.txt).

- Fault 1, Job infra-vsa-f1-bcf8w: exit 1 at line 192, 0 PASS. .../f1/infra-vsa-f1-bcf8w-skvkj/test.log#1798885997472889, sha256 db1397ffb57b7a7b621dbb7c285b242ddc073756f8ca7446bdb3895eb24a0b62.

- Fault 2, Job infra-vsa-f2-nnbl2: exit 1 at line 630, 10 PASS. .../f2/infra-vsa-f2-nnbl2-zgs8g/test.log#1798886029832138, sha256 635b9bde5b96ad1bdbf4aeea767ab443e0af8991fbe82bd78bd25fbcec124db5.

- Fault 3, Job infra-vsa-f3-btzdn: exit 1 at line 186 called from line 534, 7 PASS. .../f3/infra-vsa-f3-btzdn-rcswt/test.log#1798886069790084, sha256 b0252cd467db0a2f19ad36c82cdc056c79a8fcda41e6378ad74770814b1fc722.

- Fault 4, Job infra-vsa-f4-hnhtr: exit 1 at line 760, 13 PASS. .../f4/infra-vsa-f4-hnhtr-45k4x/test.log#1798886029394008, sha256 cbf20ec7a42dcb640e434e6d235865fa9b188981c550468dd532b97dc15d136f. This fault changes .github/workflows/envoy.yaml, not legion/proven-sessions.sh.

- Where each part of the check is shown, as lines of .github/scripts/legion-proven-sessions_test.sh at 74b7be72:
  1. Exact fleet read, parked and active daemons, and a missing daemon with no Dispatch call: :190-198 and :200-245.
  2. The real CLI against a scripted loopback authority, with the actor session, malformed identities and 4xx refusals: :436-526. A real Dispatch against an unproven session: the group at :343-494 of the same file at agent-infra 6f3460f7517a80386b15fcb3118cfa824439641c (branch infra-3570/session-activation-unproven-caller), with its refusal assertions at :476-481 and the settings-scoped session at :483-492.
  3. Wrong Dispatch, positive or unreadable shared-token counts, failed setup, a lost reply and a retry, each with no write: :528-633.
  4. The recorder without its tool and the report step: :635-718 and :758-768.
  5. Controls: rows 1-5 and 2.1 of v-session-activation.tsv, with 1.patch-5.patch and 2.1.patch.

- Since 2027-01-02T11:27:43Z row 5 records hosted runs at agent-infra 6f3460f7517a80386b15fcb3118cfa824439641c, one commit on 74b7be72 that adds the group against a real Dispatch (run id vsa-unproven-20270102T1042Z). The Jobs ran the test as a non-root user with `--dispatch-tarball`, `--dispatch-server` and `--postgres`. Their inputs were:
  - gs://theorem-build-io/in/infra/vsa-unproven-20270102T1042Z/input.tar.gz#1798888996794041, sha256 c90433bd1ba02539a6e75b643924bec6bec915276361cfe77c975f07c8ecd875: the tree, the test tools and the fault patch.
  - envoy-dispatch from sjawhar/legion a81f3478b34d4d3633df8fcad93d7294aec41c52, built with go1.27.5 in Job infra-vsa-dispatch-build-mzzkr: gs://theorem-build-io/out/infra/vsa-unproven-20270102T1042Z/build/infra-vsa-dispatch-build-mzzkr-h6bgw/envoy-dispatch#1798886713674540, sha256 2a9b539ab38ea9f54702d892a87cbb54e68c7b13f5fb70e81dacbd33628f1e2e.
  - PostgreSQL 18.7 with pgvector and pg_textsearch: gs://theorem-build-io/in/infra/vsa-unproven-20270102T1042Z/postgresql-18.7-vector-textsearch.tar.gz#1798888546618037, sha256 9a5df5b29e44d9cb3d15ca6e502d2064548dc3da2fa9ba95f6273f113d824b52.
  - Fault 5: gs://theorem-build-io/results/INFRA-3570/v2f/v-session-activation-fault5-6f3460f7.patch#1798889254367747, sha256 c19af294bf005612d7484c332a47076e477d40f9c129b8c8412bd8a022c3cdc5. It applies with `git apply` at that head.

- Clean, Job infra-vsa-live-clean-m7qhm: exit 0, 16 PASS. gs://theorem-build-io/out/infra/vsa-unproven-20270102T1042Z/clean/infra-vsa-live-clean-m7qhm-6gxmh/test.log#1798889068426817, sha256 de2d69271abeb8ad894563f40a2c1436a8d1e5d9c7c9ed9cca7849d3e641ecaa (observed/6f3460f7/clean.txt).

- Fault 5, Job infra-vsa-live-f5-df2lg: exit 1 at line 478 of the new group, 4 PASS. Dispatch still answered 403 and kept the setting off, and the faulted switch read it back. gs://theorem-build-io/out/infra/vsa-unproven-20270102T1042Z/f5/infra-vsa-live-f5-df2lg-494bs/test.log#1798889048961746, sha256 cdb710999de19863a6d7b468d908859afca0879c519ab3f035b2afa2c3a82fd9 (observed/6f3460f7/5.txt).

- Since 2027-01-02T11:47:27Z row 2.1 records a second control for an unproven caller that gets through. Faults 2 and 5 change the switch; 2.1 changes only Dispatch. 2.1-dispatch.diff, on sjawhar/legion a81f3478b34d4d3633df8fcad93d7294aec41c52, makes the route for PUT /api/v1/projects/{key}/proven-sessions declare a signed-in caller. That route then skips both gates that answer 403 OAUTH_SCOPE_REQUIRED to a credential without the settings scope: the route's scope gate and its controller gate. Run id vsa-admit-20270102T1142Z, Job infra-vsa-admit-6thdc. The Job built envoy-dispatch with the diff, then ran the test at agent-infra 6f3460f7517a80386b15fcb3118cfa824439641c, with no other change, as a non-root user on that server.
  - Server: gs://theorem-build-io/out/infra/vsa-admit-20270102T1142Z/f2.1/infra-vsa-admit-6thdc-wzb9x/envoy-dispatch#1798890332214727, sha256 0ad1cdaf46c86fe2fad3c77d2d5c84582ea26b7b21cda37336cbb502b54b01a5.
  - Log: .../f2.1/infra-vsa-admit-6thdc-wzb9x/test.log#1798890335557813, sha256 2bfc3232e09def6e3d0e668b72123788cd570ce233506eba531923f737638fdf (observed/6f3460f7/2.1.txt). The switch wrote the setting and reported it on, and the new group failed at line 476, its exit-status assertion, with 4 PASS.
  - An earlier attempt, run vsa-admit-20270102T1136Z, bypassed only the scope gate in requestkit/route_callers.go. The controller gate still answered 403, and the test passed all 16 groups with the clean log, so this map does not use that diff.
