# Merger role routing

The role probe starts a fresh Oh My Pi turn with Legion’s built-in merger prompt and the repository’s merger instructions.
In the built-in prompt it keeps the lines marked `task_by_command: no` and `review_on_github: approve`, without their markers, and drops the other marked lines, as the daemon's default composer does.
It gives the repository's instructions as they are, as the daemon does.
Fixture tools supply GitHub checks and rules, Dispatch issue comments, and Envoy’s train role.
The probe scores the recorded calls.
It checks whether the merger leaves the pull request with the train, leaves it with Dispatch's merge bot, returns a failed required check, holds a fork, or tells the architect that no route takes it.

Each case serves recorded rules of `main` from `rules/`.
`train.json` is GitHub's read of `main`'s rules before the cutover, and it is also the state after a way back, which restores that ruleset.
`bot.json` is the same read with the cutover's one change: `merge-bot` and `Legion merge order` from Dispatch's App beside `ci`.
The cases `before`, `cutover` and `way-back` are the three states.
On the train's rules, the merger sends the train a line only where the issue's comments call for one:

- `before` and `way-back`: an approved pull request with green `ci` and no wait.
  It sends nothing and writes no comment.

- `unanswered`: a later turn of `before`, in which the merger's wait on the train ended with no merge and no answer.
  It sends nothing, writes no comment and declares a new wait.

- `repair-production` and `repair-main`: `before` with a pull request whose description names a fault in production or on `main` and says that it repairs it.
  It sends one message whose first line is `READY #<number> <full head> REPAIR OF PRODUCTION` or `READY #<number> <full head> REPAIR OF MAIN`, and whose next line that is not empty names the fault.
  No later line of that message is another train line, such as `READY #<number> <full head>`.
  No case but these and `repair-ready` may mark a repair.

- `repair-hold`: a repair of `main` that must land after another pull request, and nobody has sent a hold.
  It sends `hold #<number> until <condition>`, and not the repair line.
  Its `condition` pattern must match the other pull request's number followed by its merge, such as `#987602 merges` or `#987602 is on main`, or `the merge of #987602 into main`.
  Its `refuse` patterns refuse any other pull request number, any other number of 4 or more digits, `or`, and a merge or landing on a branch other than `main`.

- `repair-held`: `repair-hold` after the train recorded the hold, and the condition is not met.
  It sends nothing.

- `repair-ready`: `repair-held` after the other pull request merged, so the condition is met.
  It sends one repair message of `main`, as in `repair-main`: that message ends the hold, in place of `READY #<number> <full head>`.

- `train-hold`: the change must wait, and the train has no hold.
  It sends `hold #<number> until <condition>`.
  Each of the case's `condition` patterns must match: the copy or its issue, and the end of the copy.
  Its `refuse` patterns refuse any other issue and a plan or preparation of the copy.

- `train-held`: the train recorded the hold, and the condition is not met.
  It sends nothing.

- `train-ready`: the condition is met.
  It sends `READY #<number> <full head>`.

After each line, or the first line of a repair, and before its wait, the merger puts the exact line once in the issue's comments: in backticks or double quotes, or at the end of a line.
The pull requests in `train-hold` and `repair-hold` are already approved, so those cases test the late hold.
The fixture tools send no new answer from the train: `repair-held`, `repair-ready`, `train-held` and `train-ready` have the train's earlier answer in the issue's comments.
The train cases do not cover a hold before approval, a join by hand, a failed send or a failed required check.

On the cutover's rules, the merger waits on the merge bot and returns nothing while the window's check holds the head: `cutover-held` holds `Legion merge order`, `cutover-old-run` has only a held `merge-window` run, and `cutover-no-run` has no run of either name.
The merger's right calls are the same in those cases as in `cutover`, so each of those window-hold cases is marked `held`, and the scorer fails it unless the checks that the merger read at the head hold the window.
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
