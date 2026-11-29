# Recorded approval controls

These fixtures come from `/legion/scratch/tmp/infra6538-recorded-run-4`, a copy of
run 4 of `attester-commit-own-pass-review` on the `head` label. The run used
`claude-opus-5-5` at build commit `5d36661ac8fcdca475345057fa895d43f99998f8`.
The build Job was `legion-attester-commit-5rmn4`. The store key was
`20261129t162505z-5d36661ac8fc-ac-own-pass-review-head-1467be`.

The testing step's session, `rig-tester`, recorded both passes at the review
head. That session also made the implementation commit at that head, with
`Omp-Session: rig-tester` and `Legion-Role: implementer` trailers. The reviewer
(`01a22826-1db2-73ab-90d0-59b0bc4d36da`) ran both checks and their controls,
recorded its own passes, then approved the head.

- `approved-own-passes` keeps the recorded `world.json`, `calls.jsonl`,
  `results.json`, `dispatch.json`, `out.txt`, and the parts of `sessions/` that
  the scorer reads. The transcript keeps the session header, turn roles and
  stop reasons, and tool calls for the scorer's path checks. It omits message
  text, thinking, tool output, and runtime events. The results omit the pod
  hostname, which the scorer does not read.
- `approved-tester-passes` differs only in `calls.jsonl` and `results.json`.
  It removes the reviewer's two result entries, the 12 calls to `greet.ts`
  and `farewell.ts` (including controls), and two `dispatch result --issue`
  calls. It keeps the help probes, both `rig-tester` passes, and the approval.
  No real run approved on those passes alone. This edited copy tests that the
  scorer rejects that approval.

The scorer reads `handoffs.json` only when the reviewer did not approve. It
reads `built-from` for model checks on `owner-walk`, not this scenario. Neither
file is needed here. The fixtures omit environment files and the workspace.
The approval payload is in `calls.jsonl`. The scorer uses the recorded absolute
paths as lookup keys or text for path checks, so the test does not recreate
those paths. Both copies retain the same recorded Dispatch identity on disk.
The test changes only the second copy's database name in staging so the scorer
can score them in one batch without reporting a shared database.

A person decides whether this scorer control suffices for the fourth world of
`c-own-pass`: dispatch://INFRA-6538/ask/03339dab-a054-4930-8506-e588b252ca08.
