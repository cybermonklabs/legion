# Plants for the native refill exception (INFRA-9347, scratch)

Scratch for the one approved test above 60 s, `//packages/envoy/scripts:e2e_refill_native`
(approval: dispatch://INFRA-8473/ask/babeb8d4-4316-46c1-84b7-4004cdd5516a#b-b6). The commit before
this one applies a prototype of the exception to `bazel/slow_tests.py` on top of #15441's head
`d4b0d464`. Nothing here runs Bazel. Do not merge this branch.

## Run the plants

From the repository root:

    python3 -I -B scratch/slow-check-gaps/plants.py scratch/slow-check-gaps/inputs.json p15441 bazel/slow_tests.py

The last line counts the failed plants; the exit status is 1 if any failed. Expected:

| `slow_tests.py` | Result |
| --- | --- |
| this branch (the prototype) | `0 FAIL` |
| #15441 head `d4b0d464` | `12 FAIL` |
| main `fb444f57` | `16 FAIL` |

To judge another head (for example #15408's), run from a checkout of that head, so that the
checker's `bazel/` modules (`bazel_patterns.py`, and `size_ratchet.py` and `ratchet_moves.py` at
#15408) are that head's:

    python3 -I -B "$plants/plants.py" "$plants/inputs.json" p15441 bazel/slow_tests.py

`check()` reads `.bazelrc`, the 17 workflows and `bazel/slow-tests.tsv` from the `p15441` entry of
`inputs.json` (#15441 head `d4b0d464`), not from the working tree. The other modules come from the
working tree's `bazel/`. `plants.py` sets `BAZEL=/bin/false` and replaces
`bazel_patterns.query_lines` with a function that answers a one-label query from the plant's own
head graph (and fails the plant for any label it does not hold), so #15408's selector-preserving
query of the native label sees the same record as the flattened graph. The plant record carries
#15408's nine approved runfiles and `local`/`flaky` set to False. The plants match these texts:
`a new test above 60 s`, `row added after the change base`, `bazel/slow-tests.tsv` (P4a, P4b), and
the approval link in standard output.

## Result at #15408 head `2382f34b`

31 PASS, 7 FAIL, 2 INFO (output: `plants.out` beside the fetched head). P1-P7 all pass.

- P9 fails by design: #15408 checks the native declaration even when the target becomes short.
  I1 and I2 are refused for the same reason.
- T0 (3,601 s native, 61 s other, 61 s `_shard_0`), T1, T2, T3 fail as they do at main: the head is
  based on main, whose time check does not judge an sh_test attempt. #15408 does not change the
  time check. At #15441 head `a8fadbe5`, T1 (1,800 s) and T0 at 3,599 s exit 1 with
  `over 60 s, and bazel/slow-tests.tsv has no row //packages/envoy/scripts:e2e_refill_native *`,
  and #15408 refuses that row.

The same harness change keeps the earlier counts: 0, 12 and 16 FAIL for this branch, #15441
`d4b0d464` and main.

## What the plants check

- P1: the approved target, new, exact declaration, no row: accepted, and the approval link is printed.
- P2, P3, P7: a second target with the same declaration (another label, both together, a rename): refused.
- P4a-c: an added row (`native *`, `native -`, an unrelated one): refused.
- P5, P5': a changed declaration of the approved label (tags, shards, args, platforms, srcs, env,
  env_inherit, size, timeout), when it is new and when it already exists: refused.
- P6: a row that moves the approved limit to another label: refused.
- P0, P0b, P9: an unchanged graph, a new 60 s manual test, and the approved target cut to
  small/short: accepted.
- T0-T3 (the time check, `slow_tests.py cases`, with an sh_test attempt that left only Bazel's own
  test.xml): the approved target passes at 3,599 s and 1,800 s (printing the approval) and is refused
  at 3,601 s and 3,700 s; another label passes at 60 s and is refused at 61 s and 1,800 s; a
  `..._shard_0` label is refused at 61 s.
- I1, I2 print INFO only: a lowered timeout (a tightening, which the exact declaration refuses) and
  the target as a short wrapper's inner test.

The flattened graph cannot show a `select()` whose non-default branch holds the approved values, so
no plant here covers that; #15408's `size_ratchet.py` covers it with a second, selector-preserving query.

## Other scripts

- `replay.py`: the reproducer of dispatch://INFRA-8473/artifact/watch-slow-check-9cfd531a-json@v1,
  with the record built from #15408's constants. It runs the `slow_tests.py` held in `inputs.json`
  (`main` or `p15441`), not the tree's. From a directory whose `bazel/bazel_patterns.py` is blob
  `960ab474`: `python3 -I -B scratch/slow-check-gaps/replay.py scratch/slow-check-gaps/inputs.json main`.
  It ends `exact additional refusal reproduced` at both entries.
- `respell.py`: two changes that hand a removed slow target's limit to a new target by respelling
  its move row. Both are accepted at main, at #15441 `d4b0d464` and at #15408 `2382f34b`; #15441
  `a8fadbe5` refuses the second:
  `python3 -I -B scratch/slow-check-gaps/respell.py scratch/slow-check-gaps/inputs.json p15441 bazel/slow_tests.py`.
- `timeplant.py`: one synthetic attempt for `slow_tests.py cases`; `plants.py` calls it.
