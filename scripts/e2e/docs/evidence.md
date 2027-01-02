# Evidence checks

`evidence-subjects.py` reads a Dispatch results JSON file with `--results` or fetches it with `--live`.
It emits JSON Lines with each distinct pull request or branch subject, a `standing_pass` record when Dispatch says a check's pass stands, and `difference` records for missing or mismatched subjects.
A branch subject uses the Dispatch merge commit as its `head` and has a null `pr`.

```sh
python3 scripts/e2e/evidence-subjects.py --results results.json --live-heads > subjects.jsonl
```

Specify `--live-heads` to read current GitHub references or `--heads heads.json` to read a snapshot.
The snapshot maps `owner/repo#number` for pull requests and `owner/repo:branch` for branches to records with `head`, `state` and `branch`.
A matching head from the snapshot is required for a proved verdict.
Use `--checks-for HEAD` to print only the check IDs that name that Dispatch commit.
The selector exits two if it cannot read its inputs.

```sh
python3 scripts/e2e/evidence-compare.py --cases "$CASE_MAP_DIR" \
  --subjects subjects.jsonl --legs leg-artifacts --results results.json \
  --publisher-session "$EVIDENCE_PUBLISHER_SESSION" --require-proved "$CHECK_ID"
```

The comparator emits findings, a `proved` or `not_proved` verdict for each check, and summary counts.
Repeat `--require-proved` for each check whose proof is required and `--publisher-session` for each trusted publishing session.
It exits one for an evidence error or a required check that is unproved, and two for unreadable or invalid inputs.
Missing evidence appears in the verdict's `reasons`.
The summary's `mapped_planted_faults` counts `control_case` entries in the map.

A standing Dispatch pass must name the check ID and full check digest, match the repository, pull request or branch, and commit of the selected subject, and cite the exact GitHub Actions repository, run, job and attempt.
A citation can be an Actions URL ending in `/runs/RUN/attempts/ATTEMPT/job/JOB` or an object with `repo`, `id`, `job` and `attempt`.
The cited artifact must report `passed`.
A stale or closed unmerged subject, missing GitHub head, untrusted publisher, or skipped, excluded or failed Dispatch result blocks proof.

Provide one JSON artifact per completed leg.
Both nested `subject` and `run` objects and flat fields (`repo`, `pull_request`, `head`, `branch` or `base`, `tree`, `run_id`, `job`, `attempt`) are accepted.
A branch leg must name its branch.
Use `--git-dir DIR` to verify the checked-out tree and distinguish an ancestor from an unrelated pull request head.
Case records require a `target` matching the TSV row and a result in `terminal` or `end`.
An abbreviated check digest is reported with `abbreviated_leg_sha` and leaves the check unproved.

Each TSV is named `<check_id>.tsv` and records the full digest in `check_sha256`.
A treatment and a `control_case` must each pass.
A `none` runner documents a gap and uses the target column for its reason.
The comparator reports those gaps as `no_test`.

A patch starts with `Fault:` and a nonempty `Expect:` regular expression, followed by `diff --git`.
Use the assertion message in `Expect:` without its source line number.
The same named case, target and fault ID must pass in phase `baseline` and fail in phase `fault`.
The fault records the applied `patch`, its `patch_sha256`, and `applied: true`.
Each fault case provides its own `first_failing_line` for matching against `Expect:`.
The comparator accepts `fail` or `CONTROL_FAILED_AS_EXPECTED` as the fault terminal and reports a control that stays green as `missing_negative` with reason `control_stays_green`.

Run the fixture suite from the repository root.

```sh
python3 -B -m unittest scripts.e2e.evidence_test
```
