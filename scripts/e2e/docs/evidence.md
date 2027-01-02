# Evidence checks

`evidence-subjects.py` lists the pull request and branch commits Dispatch names for each check.
It emits JSON Lines, with a `subject` record per check and commit and a `difference` record for each stale head, closed unmerged pull request, merged head mismatch, or check without a subject.
A branch subject carries its merge commit as `head` and has a null `pr`.
The exit status is zero after a successful read and two when the tool cannot read its inputs.

```sh
python3 scripts/e2e/evidence-subjects.py --results results.json --heads heads.json > subjects.jsonl
```

A head snapshot maps `owner/repo#number` to `head`, `state`, and `branch`.
Use `--live` to read the current Dispatch results and `--live-heads` to look up pull request heads on GitHub.
Use `--checks-for HEAD` to print only the check IDs that name a given Dispatch commit.

`evidence-compare.py` checks the runner's leg artifacts and Dispatch results against the selected subjects and case maps.
Provide one JSON artifact per completed matrix leg in the artifact directory.
Pass `--publisher-session ID` for each publishing session whose Dispatch passes must have a passed leg at the same head.
A GitHub Actions run or attempt cited by a Dispatch result restricts which artifacts can back that result.
Use `--git-dir DIR` to check Git ancestry when a leg names a different head for the same pull request.

```sh
python3 scripts/e2e/evidence-compare.py --cases tests/census/infra-3570 \
  --subjects subjects.jsonl --legs leg-artifacts --results results.json \
  --publisher-session "$EVIDENCE_PUBLISHER_SESSION"
```

Each case map is named `<check_id>.tsv` and carries the full Dispatch check digest in `check_sha256`.
A treatment must pass, and a `control_case` must pass by asserting that a deliberately bad input or state is rejected.
A patch control must pass on the baseline and fail with the fault applied.
The first failure diagnostic must match the regular expression in the patch's `Expect:` line.
Leg artifacts can use either a nested `subject` and case `terminal` fields or the runner's flat fields and case `end` fields.
For a patch with a recorded fault phase, `fail` and `CONTROL_FAILED_AS_EXPECTED` are accepted failure terminals.
A patch that stays green produces `missing_negative` with reason `control_stays_green`.
A `none` runner documents a case that has no runnable test and supplies its reason in the target column.
The comparator emits `no_test` for each such row and `unmapped_check` for a subject with no runnable cases.
A leg can carry a matching digest prefix of 12 or more hexadecimal characters with an `abbreviated_leg_sha` warning.
A closed unmerged pull request cannot back a Dispatch pass.

The comparator emits JSON Lines findings and a final record with the error, warning, and mapped planted fault counts.
It exits one for evidence errors, two for unreadable input, and zero for a comparison with no errors.

Run the fixture suite from the repository root.

```sh
python3 -m unittest scripts.e2e.evidence_test
```
