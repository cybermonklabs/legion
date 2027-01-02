# v-issue-create-scope-combined (sha256 3b1f4d71f0eb91a091fc45c9de3a44a89e6f027a6551414883435bfd058c3e78)
The twin's words are the words of v-issue-create-scope, so its rows are the same rows with this
check's sha256, naming the one patch file of v-issue-create-scope, and with the target labels this
twin's own map uses (TestEveryIssueCreatorRequiresItsAuthorizedScope on issues_test_shard_1).
Nothing is struck, nothing is STAYS_GREEN, and no fault needed a historical commit. The reasons per
fault, the round-2 fault-7 patch, the round-2 treatment rows and the verdict on the fixed-session
`none` row are in faults/v-issue-create-scope/notes.md; they hold for this twin too.
- Faults 5 and 6 use TestPodGivesIssueCreateToTheNamedPodAlone
  (//packages/envoy/internal/cipher/identity/kubernetes:kubernetes_test), which this twin's map does
  not hold (the twin maps the named-pod grant to the oauth tests). The test is green without any
  patch (runs/v-issue-create-scope/baseline-T3.log), so the twin gets a `treatment`
  row for it beside the two control rows.
- Fault 4: this twin's map has the same wrong `none` row for the case
  `controller_A_refused_in_public_project_B_/api/v1/issues_external=false`; the case exists and
  runs, fault 4 has a normal control row, and FAULTS-3 drops the `none` row here too.
- The twin's map has no `control_issue_create_scope_fixed_session` row; fault 6 is shown by the
  kubernetes control row, as in the original check.
- Round-2 treatment rows, the same as the original check's: TestIssueCreateProductionKind subtest
  control (script scripts/e2e/issue-create-production-kind.sh, the earlier Dispatch build with the
  current daemon, create (1)), TestEveryIssueCreatorRequiresItsAuthorizedScope enforcement_off
  neither-scope cases on both routes, and TestIssueCreateReceiverLive subtest on (create (7) with a
  person credential from the real sign-in flow).
