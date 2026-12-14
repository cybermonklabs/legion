# LINUX-3830's input file in LINUX-3425's two-build writer witness, at witness commit d7629db3 (preliminary)

**Preliminary.** The witness commit `d7629db3472385a5a6a82fff80b6fe4160911414` (on `legion/LINUX-3425`) is not yet qualified by LINUX-3425's tester.
These results count only after LINUX-3425's tester qualifies this commit, or after a diff shows that the qualified commit's witness file and loader are byte-identical to this one's.

## What ran

Everything is as in `../witness-run-d1f80bc1-8443166b/` except the witness commit:

- Current build `8443166bacb002abb3f6103cb5410c693c9e14f0`, earlier build `bd820770ac4475b2a67483b2efa509722a8e97ec`.
- Witness: `twobuild_writer_transition_test.go` from `d7629db3` (SHA-256 `e08e3d330bd75f9e312eb1f700e208434c77c6e8609ad33cd33a18e621176408`). Its only change from `d1f80bc1` is in the restore route: after a miss in the full settle-delay window it dials the other build again, takes the paragraph out and puts it back, and polls again; only a second miss fails the cell. Its default input file is unchanged (SHA-256 `70f4a6d1488b38729ddf808b0c7e35174ce303b3161a1f45c32c3d5ce659ff15`).
- Inputs: the same frozen file (SHA-256 `c88e3bbd21ceb21de48002b29bceaf1ce025c812553277e7bd74098e3d4e4496`); the run's fresh capture of the current writings gave the same file it read before (SHA-256 `7c7f3e1cf760d20099b65eec904db8c8e48cadba1fc7cc4088133ed6b4a9fdf9`).
- Bundle: `gs://theorem-build-io/in/linux/LINUX-3830/witness-d7629db3-8443166b.tar.gz`, generation `1797237297605615`, SHA-256 `bdd2c6e597a9423833043343ca7c4c4ef0191a39dffecc29e28b883d43ac38d3`.
- Job: run `20261214T083501Z-8443166bacb0-d6ca` in `builds-linux`, class `build-nosandbox`, one pod; archive `gs://theorem-build-io/out/legion/20261214T083501Z-8443166bacb0-d6ca/artifacts.tar.gz`, generation `1797239607546296`, SHA-256 `99dfddbf6a74246671ee2cb83fe88f276acd341a50eaf5ee0d395021b04a664f`.

All 15 prerequisite steps exited 0. All 8 row runs exited 1, and the configuration exit is 1. `summary.json` says `complete: true`, `has_named_cell_skips: false`, `native_checks_passed: false`.

## Result

Leaf cells: row A 37,206 pass and 17,842 fail; row B 15,179 pass and 5,820 fail; none skipped.
`classes.json` is `python3 ../witness-run-d1f80bc1-8443166b/witness-classify.py <archive>/out classes.json` (the witness's two report lines are still lines 663 and 680):

| Class | Row A | Row B |
| --- | --- | --- |
| earlier-writing-stored | 17,364 | 5,640 |
| refused | 420 | 180 |
| settlement-not-owed | 58 | 0 |

Against the run at `d1f80bc1`, every changed cell is in the restore route: 72 cells failed only there and 51 only here, and no cell of another route changed.
The restore precondition still failed after the second mark in 58 of 118 documents (52 inputs; 45 with the edit by the earlier build's room, 13 by the current build's); 60 documents restored.
A diagnostic copy of this witness ran row A of shard 0 (run `20261214T091728Z-8443166bacb0-9d6c`, archive SHA-256 `9cbb3ae06d45a3fd2128b336ec62a713ca4550d9596e0faea8272dcb7f766c07`; not the witness of record). `restore-diagnosis/` holds its patch, driver and log lines. 16 of 30 failed; in each, the document's latest version moved from 2 to 3 during the first 10-second poll and no pending-settlement row was seen, and the second mark left the version at 3 and wrote no row.

LINUX-3425's implementer then found the cause in the witness, by Envoy at 09:24Z on 2026-12-14: a room's last browser leaving runs its settlement at once (`internal/dispatch/docs/websocket.go`, `settleLastPeer`, wired as `OnLastPeer` in `service.go`, also present in builds without #8766). The restore control closed its editor before polling, so the leave could settle the edit and clear the mark, and the second mark was made the same way. Their commit `c1e93c9f05ecaa3021d19e13099f88843903f97a` (witness SHA-256 `c1681d6fff07ae2e519b6ff0c8a2de8ec7d62cee2c2d2347154b0ba60b46756a`) keeps the editor in the room until the DELETE returns and makes one mark. LINUX-3830's file runs again at that commit, and that run replaces this one.
