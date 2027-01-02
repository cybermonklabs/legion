# v-issue-create-production-candidate (sha256 163ad531834850064c05424f8b0253855418fa98d2127a3a2675324a5b07ce6f)
- Fault 1: no struck fault, no historical proof, no STAYS_GREEN. It has two rows.
- Row 1, mutant (kept from round 1): 1.patch removes the create routes' issue-create refusal, the
  one difference a build from before the scope has. TestEveryIssueCreatorRequiresItsAuthorizedScope
  then answers the neither-scope creates 201 on both routes. The patch is the same text as
  v-issue-create-scope/1.patch but kept as this check's own file.
- Row 2, existing case (round 2): TestIssueCreateProductionKind, subtest `control`, plants the
  approved control itself. scripts/e2e/issue-create-production-kind.sh (without --scope) builds a
  Dispatch from the commit before DISPATCH_ISSUE_CREATE_SCOPE (it refuses a control tree that reads
  the setting) and runs the same rig as the candidate arm: the current daemon, the real broker, real
  architect and controller sessions and the real exchange. The arm requires that the check reads
  FAIL at architect-create-refused because the architect's `dispatch issue` with the title
  'issue-create probe' answered 2xx, exited 0 and the architect's issue list holds that title. It
  then closes that issue with `dispatch issue-update --status done --reason <reason>`, whose reason
  names the probe ("...let the architect's 'issue-create probe' create this issue, and the check read
  that as a fail"), and reads it back as done. Any other outcome fails the subtest, so the
  `control_case` row must pass.
- Runner and target: no Bazel target runs TestIssueCreateProductionKind. The test carries
  `//go:build e2e`, the daemon_test target is built without that tag, and
  tests/census/infra-3570-work/target-changes-2.tsv reads this check's map row
  (//packages/daemon/internal/daemon:daemon_test_shard_1) as NO_TARGET. scripts/proof-selection.tsv
  lists no row for it, since scripts/e2e/issue-create-production-kind.sh selects it
  (`test=TestIssueCreateProductionKind`). The map's job takes only the runners bazel and none, so
  both rows of this test (the treatment row and the control_case row of fault 1) are `none` rows
  that name the script. They replace the map's NO_TARGET row daemon_test_shard_1.
- Run in this pod on 2 January 2027 at 08:41Z to 08:55Z: `scripts/e2e/issue-create-production-kind.sh`
  (without --scope) at 70f7234a1d5d, with the worker image the release workflow published for that
  exact commit (ghcr.io/cybermonklabs/legion-worker@sha256:9d0dcf69483cca753628ce7bdc5e1759724e4ab40ec409497e24263d0bd551fc).
  - `--- PASS: TestIssueCreateProductionKind/control (132.84s)`. The control arm read
    "CHECK v-issue-create-production control: FAIL at architect-create-refused" (the architect's
    `dispatch issue` exited 0, Dispatch answered 201 and holds ICPROBE-2 titled 'issue-create probe'), then
    closed ICPROBE-2 with `--status done` and a reason that names the probe. So the fault 1
    control_case row is shown.
  - `--- FAIL: TestIssueCreateProductionKind/candidate (77.35s)`, at architect-whoami: the whoami
    answered the session of place-1, the issue pod's other role. The cause was the test's model stand-in,
    not the product. Every role's addressing names its own role topic and then its architect's, and the
    stand-in gave a request the script of the first scripted topic its system prompt named. So place-1's
    own task turn (the only turn in that window; the architect's queued probe was dropped and it took no
    turn) got the architect's script and ran it with place-1's credential. The broker registered the two
    sessions of the pod with two thumbprints (architect jVGMB0Ccyi... generation 2, place-1
    vMcp3MmISR... generation 1).
- Second run, 09:36Z to 09:51Z, same commit and image, with the stand-in repaired in
  issue_create_kind_support_test.go (a request takes a script only for its own role topic, the one named
  after "your role topic is"): `--- PASS: TestIssueCreateProductionKind (239.45s)`, control 129.85 s and
  candidate 109.60 s; "CHECK v-issue-create-production control: FAIL at architect-create-refused" and
  "CHECK v-issue-create-production candidate: PASS". The architect's scripted calls ran in the
  architect's own turn, and its whoami answered the architect's recorded session.
  - The script must run under the system bash with a work directory that the Docker daemon can see:
    its default, XDG_RUNTIME_DIR, is not visible to a Docker daemon in another container, so the run
    set RUNNER_TEMP to a directory on the shared work volume.
- Fault 2 (the close loses its reason):
  - Mutant 2.patch changes packages/envoy-client/src/dispatch-commands/issues.ts so that
    `dispatch issue-update --status done --reason` skips the comment that carries the reason and
    still sends the close. The CLI exits 0 and the issue reads done, so the status read alone
    cannot see the loss.
  - TestIssueCreateProductionKind's control arm now reads the probe issue's event log
    (GET /api/v1/issues/<key>/events, a route the pre-scope control build also serves) after the
    close, and requires a comment.created event whose body holds the close reason, followed by an
    issue.closed event by the same actor. Under the mutant it fails with "holds no stored reason
    for its close". The Dispatch server of the control arm is the older build, so the mutant is in
    the CLI, which the worker image bundles from this checkout: the hosted run must use a worker
    image built from the patched head.
  - Its row is a none control row for the same reason as the kind treatment: no Bazel target runs
    the kind proof, and the proof program runs only bazel rows.
- Fault 1 replay (2027-01-02): the patch applied on d4860c2e and run with the row's subtest filter
  fails both named subtests at "want 403 ISSUE_CREATE_SCOPE_REQUIRED" on issues_test_shard_1 and on
  issues_test_shard_2 (cases.py VERDICT OK for each), and the unpatched base passes on both, so the
  candidate's shard_1 row and this twin's shard_2 row are both right.
- Fault 1 Expect (2027-01-02): the refusal check at issue_create_scope_test.go:106 prints the
  response body, which ends in a newline, before ", want 403 ISSUE_CREATE_SCOPE_REQUIRED". The
  proof drivers of main and of the hosted Kind run keep only the first line of each failure
  message (the file.go:N: line), so the Expect now names that line: the assertion at :106 got a
  201 with a created issue as its body. The replays on issues_test_shard_1 and
  issues_test_shard_2 read OK with this Expect under the driver of main and the driver of
  check-proofs.
