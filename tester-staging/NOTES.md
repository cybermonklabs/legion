# INFRA-7548 tester staging notes (throwaway)

At the head that merges #6949 (covers the merges of main 3cb3e25b and 16c11456 too):
- Submit: ./round-next.sh HEAD BASE SFX (Jobs of dispatch://INFRA-7548/comment/35f238c6-8995-4b1c-8f5a-eb2f8b05fb0f), then run-probe.sh cmd/d7ctl/fill SFX HEAD.
- c-limits and c-v2-tenfold records state, beside their figures, as a reading (architect's ruling dispatch://INFRA-7548/comment/16500cd9-b49a-4006-923f-3b5beb3b11a0): the load harness sends no Dispatch-Trees: 1 and dispatch-seed writes no components of mode none, so neither run measures a components_reason_tree read; that read is main's #10706 cost, the same at base and head.
- New tests to run with own controls (dispatch://INFRA-7548/comment/299f1157-9d69-404a-b14d-ad78c4c8a8df, e9d2a997): the v1 compare and D7 with mode-none rows (control: drop the tree from the streamed /api/v1 path in issue_list_stream.go), and the /api/v2 changed_after/key/ancestor tree test (control: drop the tree in writeIssueListPageV2, issue_list_v2.go). Write both control patches against the head.
- Fill pass: TestAStepOnServerAnswersChangedAfterAnIssueTheReleasePassFilled with fill-noop and fill-nofill (passed/failed as required on draft 32870b76, run 20261222T090435Z-dbd22f86d65c-7230).
- c-answers: answers_check.py over findings-md, proposals-md and a list naming the head's evidence; c-architecture-notes: compare added imports/dirs/.dispatch edits with e3e957dc's footprint.
