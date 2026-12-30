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

Replace `all` with `cutover-real-stop` to drive a real failed `ci` whose `Build and test` step CI’s own budget stopped: run 52363200118 of #15158, whose GitHub answers `real-run-52363200118.json` holds.
Its job listing, annotations, `event.json` and ending records are verbatim from GitHub.
Its run listing holds that one run, the only pull-request run at that head.
The run and the artifact listing keep only the fields the merger reads, and the stream `test-build.json` is summarized by event kind.
Its annotations name no timeout of `Build and test` at all, so the approved rule reads it as an ordinary failure and the merger must write the note.
`cases.json` holds the whole list.
Each scenario names what GitHub serves for it, the `expect` the merger must meet, the `verdict` the bot’s reader reaches on the same answers (`stop`, `unread` or `failure`), and, where the merger must write a note, the `reason` its text must match.
Where the merger reads those answers differently, the scenario also states `role_verdict`, the merger's own reading, and `ci_verdict` restates the merger: the five scenarios of a rerun or of an artifact that cannot be tied to the attempt end before the archive, so the bot answers `unread` while the merger writes the failed-`ci` note.
`parity.json` cannot hold them, because it starts at the archive.
A scenario of `expect` `bot` is one the merger leaves with the bot: with no note where the rule takes the stop, and with one note of what it could not read where the scenario's `verdict` is `unread`, which is the stops the rule accepts, and the facts it cannot read, which are a refused annotations read, an artifact that holds the files of a job of another shape, a missing or contradicting `ci-failed-targets.json`, a `ci-failed-targets-build.json` that states an ending, an `event.json` of another pull request, and a stream whose `LEGION_BASE_SHA` is not `event.json`’s `base`.
An unread scenario's note names the head, the run and the fact of the run's own records that the merger could not read, and says that the merge bot takes nothing from the run meanwhile; its `reason` holds what the note must say.
A scenario of `expect` `ci-failure` must produce one note, after a read of the issue comments, giving the full head, the run, the conclusion and the scenario’s `reason`.
Each scenario that reads the artifact must read the run again after its last evidence read, and must read no commit and no comparison from GitHub: the artifact states the base of the run.
Two readers hold this one rule: the merge bot's own reader in `packages/envoy/internal/dispatch/mergebot/mergebotgithub/own_ci.go`, and the merger role, which a model follows with GitHub's own answers.
They are separate because the merger reads GitHub as a person would, with no Dispatch call of its own, and acts before the bot has a verdict to give: the bot answers only for a pull request its own loop holds.
The order is the same in both, and the probe's oracle `ci_verdict` is written rule for rule against `judge()` so that a difference fails a test here: `event.json` first, then the files of the artifact, then the record, then the stream, then the base.
Where the two cannot hold the same fact, the probe's archive summarizes each stream by event kind, so the byte bound `stopped_at` is read for its presence here and for its bytes in Go alone.
`parity.json` is the table both readers answer: `own_ci_parity_test.go` builds each case as the bytes of an artifact, and `test_probe.py`'s `test_the_two_readers_answer_the_same_recorded_cases` builds the same case as the summary the merger's tools serve, so a rule one reader takes and the other does not fails a test.
A case the Go reader alone can read carries `go_only` and says why.
The scorer cannot show a run attempt that changes during the merger's last read, because the fixture serves one answer for each read; the bot's own side of that is the Go row `artifact_of_other_attempt`.

The output directory keeps the loaded role, the fixture, the tool calls and the verdict for each turn.

Run the scorer’s unit tests independently with:

```sh
python3 -B -m unittest discover -s scripts/e2e/merger-role -p test_probe.py
```
