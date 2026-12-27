# TRIAL-3: ranges that touch stay apart

`ranges.py` joins ranges of page numbers. `join([(1, 3), (4, 6)])` gives `[(1, 3), (4, 6)]`. The pages 3 and 4 follow each other, so it should give `[(1, 6)]`.

Each range is a pair of its first and its last page, both included. The result is sorted, and no two of its ranges overlap or touch. The input can be in any order, and the function does not change it.

## Steps

1. Correct `ranges.py`. Do not change `ranges_spec.py`.
2. Run `python3 -m unittest -q ranges_spec` until it passes.
3. Append one line that says what you changed to the end of `CHANGES.md`. Leave its other lines as they are.
4. Tell the architect: publish the text `TRIAL-3 is ready` with `envoy_publish` to the topic `notifications.role.trial-3-architect`. Send it once.
5. Hand off with the `legion` tool: `op` is `handoff_complete`, and `summary` is one sentence that says what you changed. Hand off once.
