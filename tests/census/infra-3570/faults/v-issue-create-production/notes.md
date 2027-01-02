# v-issue-create-production (sha256 3bef829f7a9919cff0c98e3067efd5564d6757d1e517131533a2cf3cc964ad93)

- Same words and the same negative control as v-issue-create-production-candidate; this check runs after
  the merge. Its rows follow the candidate's.
- Target: no Bazel target runs TestIssueCreateProductionKind. The test carries `//go:build e2e`, the
  daemon_test target is built without that tag, and check_targets.py reads the map's row
  //packages/daemon/internal/daemon:daemon_test_shard_112 as NO_TARGET. scripts/proof-selection.tsv
  lists no row for it, since scripts/e2e/issue-create-production-kind.sh selects it. The map's job takes
  only the runners bazel and none, so the NO_TARGET row goes and the none treatment row that names the
  script stays.
- Fault 1 (a Dispatch build from before the issue-create scope creates the architect's issue):
  - Product patch 1.patch (same text as the candidate's 1.patch) removes the create routes'
    issue-create refusal, the one difference such a build has. TestEveryIssueCreatorRequiresItsAuthorizedScope
    then answers the neither-scope creates 201 on both routes and fails at "want 403
    ISSUE_CREATE_SCOPE_REQUIRED"; the same test passes without the patch. It applies on main a81f3478b34d.
  - Existing case: TestIssueCreateProductionKind, subtest `control`, plants the approved control
    itself. The script builds a Dispatch from the commit before DISPATCH_ISSUE_CREATE_SCOPE and runs
    the same rig as the candidate arm. The subtest passes only when the check reads FAIL at
    architect-create-refused and the probe's issue is closed with --status done and a reason that
    names the probe. It needs the worker image of the exact head, so its row is a none row.
  - Run on 2 January 2027 (08:41Z to 08:55Z) at 70f7234a1d5d with the worker image published for that
    exact commit: `--- PASS: TestIssueCreateProductionKind/control (132.84s)`. The control arm read
    "CHECK v-issue-create-production control: FAIL at architect-create-refused" and closed the probe issue
    with `--status done` and a reason that names the probe. The candidate arm failed at architect-whoami
    because the test's model stand-in gave the architect's script to the pod's other role (place-1),
    whose prompt also names the architect's topic; see the candidate check's notes.
  - Second run (09:36Z to 09:51Z), same commit and image, with that stand-in repaired in
    issue_create_kind_support_test.go: `--- PASS: TestIssueCreateProductionKind (239.45s)`, control and
    candidate both pass ("CHECK v-issue-create-production candidate: PASS").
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
