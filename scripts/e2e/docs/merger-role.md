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
`cases.json` holds the whole list. Each scenario names what GitHub serves for it, the `expect` the merger must meet, the `verdict` the bot’s reader reaches on the same answers (`stop`, `unread` or `failure`), and, where the merger must write a note, the `reason` its text must match.
A scenario of `expect` `bot` is one the merger leaves with the bot with no note: the stops the rule accepts, and the facts it cannot read, which are a refused annotations read, an artifact that holds the files of a job of another shape, a missing or contradicting `ci-failed-targets.json`, a lone `test` stream, an `event.json` of another pull request, and a stream whose `LEGION_BASE_SHA` is not `event.json`’s `base`.
A scenario of `expect` `ci-failure` must produce one note, after a read of the issue comments, giving the full head, the run, the conclusion and the scenario’s `reason`.
Each scenario that reads the artifact must read the run again after its last evidence read, and must read no commit and no comparison from GitHub: the artifact states the base of the run.
The output directory keeps the loaded role, the fixture, the tool calls and the verdict for each turn.

Run the scorer’s unit tests independently with:

```sh
python3 -B -m unittest discover -s scripts/e2e/merger-role -p test_probe.py
```
