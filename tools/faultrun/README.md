# faultrun

Replays faults against Go tests and records whether each fault is shown by a failed assertion.

```
python3 -I tools/faultrun/faultrun.py <legion checkout> <manifest.jsonl> [--rows a,b] [--jobs N] [--out DIR]
python3 -I tools/faultrun/selftest.py
```

Plain Python 3 standard library; needs `git` and `go` on PATH. The checkout is not changed:
each row runs in a git worktree of its own at the checkout's HEAD, under `--out`.

The module docstring of `faultrun.py` lists the manifest fields and the verdicts. Only a
failed assertion counts: a crash, a time limit or a compile error is never SHOWN.

`selftest.py` builds a small Go module and seven rows, one for each way a row can fail or
pass, and exits 0 only if every verdict is the expected one.
