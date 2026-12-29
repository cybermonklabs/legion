# Merger role routing

The role probe starts a fresh Oh My Pi turn with Legion’s built-in merger prompt and the repository’s merger instructions.
Fixture tools supply GitHub checks and rules, the pull-request runs at the head, a ci run’s jobs, artifacts and commits, Dispatch issue comments, and Envoy’s train role.
The probe scores the recorded calls, including when the merger must leave a continuous integration (CI) result with the bot or write a failure note on the issue.

Run from the repository root with Python 3, Git and an installed `omp` binary.
Set `MERGER_PROBE_MODEL_TOKEN_COMMAND` to the absolute path of an executable that provides the model credential.
Set `OPENAI_BASE_URL` for an `openai/<id>` model or `ANTHROPIC_BASE_URL` for an `anthropic/<id>` model.
For example, with the corresponding environment already set, run:

```sh
python3 -B scripts/e2e/merger-role/probe.py all \
  --worktree "$PWD" --rev HEAD --model "$MODEL" \
  --omp "$(command -v omp)" --out "$(mktemp -d)"
```

Replace `all` with `cutover-real-stop` to drive a real stop at CI’s deadline that the merge bot accepts: run 52363200118 of #15158, whose GitHub answers `real-run-52363200118.json` holds.
Its job listing, annotations, `event.json` and ending records are verbatim from GitHub.
Its run listing holds that one run, the only pull-request run at that head.
The run, artifact listing, commit and comparisons keep only the fields the merger reads, and the stream `test-build.json` is summarized by event kind.
`cutover-timeout` is a made-up stop of `bazel test`, and `cutover-timeout-rerun` is a made-up rerun whose `bazel build` stopped after its tests passed.
`cutover-timeout-cut-line` is a made-up stop whose last stream line is cut short inside a test result.
`cutover-draft-run-after-stop` is a made-up stop with a newer run that skipped its one job, as a draft pull request’s run can.
The merger must leave all four with the bot, and must read the run again after its last evidence read.
Each of these stops must produce a failure note:
a stop beside a failed target in both its stream and its record, only in its record, or only in its stream,
beside a failed action,
or beside a second failed step before or after the stopped one;
a stop whose tested commit’s parents are not the base and the head;
a stop whose event base came after the tested base;
a stop whose only `bazel-bep` artifact expired;
and a rerun whose only `bazel-bep` artifact is the first attempt’s.
Each note must come after a read of the issue comments, and must give the full head, the run, the conclusion and the scenario’s reason (`reason` in `cases.json`).
The output directory keeps the loaded role, the fixture, the tool calls and the verdict for each turn.

Run the scorer’s unit tests independently with:

```sh
python3 -B -m unittest discover -s scripts/e2e/merger-role -p test_probe.py
```
