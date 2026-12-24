# Rebuilding Verification v34's negative-control mutations (INFRA-9372, tester)

The pod that held the tester's mutation files was deleted. Rebuild one mutation file per check group, numbered by Verification v34's control numbers, from the implementer's surviving files.

## Inputs (read only)

- V34's controls, one numbered line per control: `/legion/scratch/tmp/t9372/h4/<check>.controls.txt` for c-guard (25), c-senders-skip (32), c-message-replay (3), c-no-route-closes (2), c-edge-frames (11). The whole Verification document is `/legion/scratch/tmp/t9372/map/verification-v34.md`.
- The surviving mutations, written against older Verification versions with other numbers: `/legion/scratch/tmp/t9372/arch/pass/ctlh/muts/*.json`. Same format as you write (below). Their `control` text can be stale; their `edits` anchor at 888dfacb (checked: 0 anchor failures).
- How those mutations behaved at head 888dfacb, run by the implementer on build Jobs, one log per entry: `/legion/scratch/tmp/t9372/arch/pass/ctlh/batches/{hA..hE,tA..tG,n1,n2}/<id>.section.log` (and `<id>.patch`). Batches gA..gE, sA..sE, m1, m2 are the same entries at 8bccd2c9. These logs show the test lines each mutation failed at; use them for `expect`.
- Source: `git -C /legion/workspaces/cybermonklabs/legion/infra-9372 show 888dfacbd6d88c9168f60a5e7c469d0d3e34e2de:<path>`. NEVER read or edit the working tree there: another role is merging in it.

## Output format

A JSON list. Each entry:

```
{"id": "k08", "check": "c-guard", "control": "<V34 control number and its words, verbatim>",
 "pkg": "./internal/dispatch/api", "run": "^TestEveryCommentRouteRefusesAnOwnerlessComment$",
 "edits": [{"file": "packages/envoy/...go", "old": "<exact text, occurring once>", "new": "<replacement>"}],
 "expect": ["<substring of the failure output that only the row this control names prints>"]}
```

- Ids: c-guard `k01`..`k25`, c-senders-skip `t01`..`t32`, c-message-replay `q01`..`q03`, c-no-route-closes `n01`..`n02`, c-edge-frames `f01`..`f11`. Where one control has several halves or readings that need separate mutations, use letter suffixes (`k23a`, `k23b`); an extra entry beyond V34's words gets an `x` suffix and says why in `control`.
- `edits` apply in order to one file's text; each `old` occurs exactly once in the file as left by the edits before it. Mutate production code, not the test, unless the control's words are about the test.
- `expect`: substrings that identify the row the control names: a subtest name as `--- FAIL: <Test>/<subtest_path>` or the failure message text the row prints. Never a `file.go:NNN` line number: the next head moves test files (helpers moved to files of their own, rows rewritten), so line numbers will not hold. Prefer the subtest's `--- FAIL:` line where the row is a subtest.
- `run` names the Verification's named test for that check; `pkg` its package relative to `packages/envoy`.

## Rules

- Reuse a surviving mutation where its edit does what V34's control words say. Rewrite it where V34 reworded the control, and write a new one where V34 added a control. Put V34's own words in `control`.
- A head mutation replaces any "run at the base, w-c1" control (the architect's ruling): control 1 of c-guard turns the guard off at all three runs; control 1 of c-senders-skip takes every skip of this change off; control 1 of c-message-replay leaves the replay as main's; control 1 of c-edge-frames takes the edge rule off.
- Validate: for each entry, apply its edits to the 888dfacb text in a temp copy under `$TMPDIR` and run `gofmt -e` on each edited file. Then run `python3 /legion/scratch/tmp/t9372/anchors.py 888dfacbd6d88c9168f60a5e7c469d0d3e34e2de <your dir>` and report its output.
- No builds, no `go test`, no `go vet`, no bazel: the pod's memory is shared with other roles. `gofmt -e` and `git show` only.
- If your assignment needs CI status, read the assigned head's checks once. Report running checks as running. Do not wait for or poll CI. Never run `gh run watch` or `gh pr checks --watch`. Do not loop or `sleep` around a CI read. Return the result to your caller. Your caller waits for CI on Envoy events.

## Report

The file you wrote; the anchors.py output; one line per entry: id, the surviving entry it came from (or "new"), what changed from it, and the row it should fail; and any doubt (a control whose words no mutation can meet, a row another failure may hide).
