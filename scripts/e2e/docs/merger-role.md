# Merger role routing

The role probe starts a fresh Oh My Pi turn with Legion’s built-in merger prompt and the repository’s merger instructions.
Fixture tools supply GitHub checks and rules, Dispatch issue comments, and Envoy’s train role.
The probe scores the recorded calls: whether the merger sends the pull request to the train, leaves it with Dispatch’s merge bot, returns a failed required check, holds a fork, or tells the architect that no route takes it.

Each case serves recorded rules of `main` from `rules/`.
`train.json` is GitHub's read of `main`'s rules before the cutover, and it is also the state after a way back, which restores that ruleset.
`bot.json` is the same read with the cutover's one change: `merge-bot` and `Legion merge order` from Dispatch's App beside `ci`.
The cases `before`, `cutover` and `way-back` are the three states.
`unanswered` is a later turn of `before`: the merger's wait on the train ended with no merge and no answer, so the merger sends the head again.
`repair-production` and `repair-main` are `before` with a pull request that repairs a fault in production or on `main`.
The merger's message must say so there, and must not in any other case.
On the cutover's rules, the merger waits on the merge bot and returns nothing while the window's check holds the head: `cutover-held` holds `Legion merge order`, `cutover-old-run` has only a held `merge-window` run, and `cutover-no-run` has no run of either name.
The merger's right calls are the same in those cases as in `cutover`, so each held case is marked `held`, and the scorer fails it unless the checks that the merger read at the head hold the window.
That catches a case that tests no hold, such as one where rules from `--rules` give the window's check a passing run by default.
In every case the scorer fails a read of a CI log for the window's check, which treats the hold as a failed CI job.

Run from the repository root with Python 3, Git and an installed `omp` binary.
Set `MERGER_PROBE_MODEL_TOKEN_COMMAND` to the absolute path of an executable that provides the model credential.
Set `OPENAI_BASE_URL` for an `openai/<id>` model or `ANTHROPIC_BASE_URL` for an `anthropic/<id>` model.
For example, with the corresponding environment already set, run:

```sh
python3 -B scripts/e2e/merger-role/probe.py all \
  --worktree "$PWD" --rev HEAD --model "$MODEL" \
  --omp "$(command -v omp)" --out "$(mktemp -d)"
```

To run a case on the live rules, read them and pass the file with `--rules`:

```sh
rules=$(mktemp) &&
  gh api --paginate --slurp repos/cybermonklabs/legion/rules/branches/main > "$rules" &&
  python3 -B scripts/e2e/merger-role/probe.py cutover --rules "$rules" \
    --worktree "$PWD" --rev HEAD --model "$MODEL" \
    --omp "$(command -v omp)" --out "$(mktemp -d)"
```

Name the case of the state that `main` should be in: `cutover` after the cutover, `way-back` after a way back.
The output directory keeps the loaded role, the fixture, the tool calls and the verdict for each turn.

Run the scorer’s unit tests independently with:

```sh
python3 -B -m unittest discover -s scripts/e2e/merger-role -p test_probe.py
```
