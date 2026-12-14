# LINUX-3830's input file in LINUX-3425's two-build writer witness, at witness commit c1e93c9f (preliminary; pair bd820770 and 8443166b)

**Preliminary**, as `../witness-run-d1f80bc1-8443166b/` says: the witness commit `c1e93c9f05ecaa3021d19e13099f88843903f97a` is not yet qualified by LINUX-3425's tester.
It is a result for the pair it ran, earlier build `bd820770ac4475b2a67483b2efa509722a8e97ec` and current build `8443166bacb002abb3f6103cb5410c693c9e14f0`, only. #9463's base has since moved to `80b021ca`; the witness runs again with the new base as the earlier build and the merge head as the current build.

## What ran

As in `../witness-run-d7629db3-8443166b/`, except the witness: `twobuild_writer_transition_test.go` from `c1e93c9f` (SHA-256 `c1681d6fff07ae2e519b6ff0c8a2de8ec7d62cee2c2d2347154b0ba60b46756a`; default input file unchanged, `70f4a6d1…`). Its restore control keeps the editor in the room until the DELETE returns and makes one mark. A room's last browser leaving settles the room at once (`settleLastPeer` in `internal/dispatch/docs/websocket.go`), which cleared the mark in the earlier witness commits.

- Bundle `gs://theorem-build-io/in/linux/LINUX-3830/witness-c1e93c9f-8443166b.tar.gz`, generation `1797240336596683`, SHA-256 `9fe820e07576917b29a7dedd08558c2f2b6530ba79919e3994ba5d0025dea20d`.
- Job run `20261214T092539Z-8443166bacb0-f2bc`; archive `gs://theorem-build-io/out/legion/20261214T092539Z-8443166bacb0-f2bc/artifacts.tar.gz`, generation `1797242210102021`, SHA-256 `e833608ea6a3a041b474930e742f523442d373f4ca98ee511297b86d3da02bf9`.

All 15 prerequisite steps exited 0; `summary.json` says `complete: true`, `has_named_cell_skips: false`, `native_checks_passed: false`.

## Result

Leaf cells: row A 38,034 pass and 18,000 fail; row B 15,179 pass and 5,820 fail; none skipped. `classes.json` is `python3 ../witness-run-d1f80bc1-8443166b/witness-classify.py <archive>/out classes.json`:

| Class | Row A | Row B |
| --- | --- | --- |
| earlier-writing-stored | 17,580 | 5,640 |
| refused | 420 | 180 |

- **The restore route now measures every document.** All 118 restore documents restored; no `settlement-not-owed` cell remains.
- **Against the run at `d1f80bc1`, only restore cells changed.** 91 failed only there (67 `settlement-not-owed`, 24 `earlier-writing-stored`), and 228 restore cells fail only here, all `earlier-writing-stored`: the restores that now run read back the earlier build's tight text.
- 2,520 failing reads of the current build after its own write remain, all `earlier-writing-stored`, as `../witness-run-d1f80bc1-8443166b/` describes.
