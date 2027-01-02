# step-values, pull request 20252: where things stand (05:20Z, 2 January)

- Head `84b6fc4112afe8742fc174e6369f217b77972009` merges main `7d3247d7`. It differs from `065311455e` only by that merge and by three lines of a fixture from #22344.
- Finished runs: store set `legion-rt-j5pkv` (90 of 90, at `0d9e3904`), API part `legion-rt-n8mk7` (74 of 74, at `0d9e3904`), web files `legion-rt-k4n7w` (120 of 120, at `0d9e3904`), API set `legion-rt-ptcb9` (262 of 264, at `f4ae16b6`), store, cmd/dispatch, inbox and asof `legion-rt-h52b5` (251 of 252, at `06531145`).
- Each red test is a fault of main, already repaired there or open as #22215, or the time limit of `TestAgreementsOfTwoBuildsStandBesideEachOther`. That test takes no longer with this change: `legion-rt-cbkf6` (main) and `legion-rt-hhvt8` (our head).
- All results are sent to the architect and the reviewer. The body (`body.v18.md`) is published.
- Left: `ci` at the head, the reviewer's approval, the tester's carried pass of `c-values-kept` at the head.
- If main conflicts again: `merge8.sh <main commit>` builds the merge, `check8.sh` checks it, `push8.sh` pushes it. Push only after the approval.
- `scratch/INFRA-10507-daemon-step` and the four `scratch/INFRA-10507-step-values-*` branches stay until the task `daemon-step` is merged.
