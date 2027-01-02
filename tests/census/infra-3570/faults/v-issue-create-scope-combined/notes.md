# v-issue-create-scope-combined (sha256 3b1f4d71f0eb91a091fc45c9de3a44a89e6f027a6551414883435bfd058c3e78)
The twin's words are the words of v-issue-create-scope, so its rows are the same rows with this
check's sha256, naming the one patch file of v-issue-create-scope. Nothing is struck, nothing is
STAYS_GREEN, and no fault needed a historical commit. The reasons per fault are in
/work/faults/out/v-issue-create-scope/notes.md.
- Faults 5 and 6 use TestPodGivesIssueCreateToTheNamedPodAlone
  (//packages/envoy/internal/cipher/identity/kubernetes:kubernetes_test), which this twin's map does
  not hold yet (the twin maps the named-pod grant to the oauth tests). The test is green on main
  without any patch (/work/faults/runs/v-issue-create-scope/baseline-T3.log), so the twin gets a
  `treatment` row for it beside the two control rows.
