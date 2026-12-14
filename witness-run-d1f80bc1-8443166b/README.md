# LINUX-3830's input file in LINUX-3425's two-build writer witness, at witness commit d1f80bc1 (preliminary)

**Preliminary.** The witness commit `d1f80bc10163d82220b2b6c397d7c3cbc6cb7ac7` (on `legion/LINUX-3425`) is the head LINUX-3425's implementer intends to hand off, but LINUX-3425's tester has not yet qualified it.
LINUX-3425's implementer said so by Envoy at 07:27Z on 2026-12-14.
These results count only after a rerun at the qualified commit, or after a diff shows that the qualified commit's witness file and loader are byte-identical to `d1f80bc1`'s.

## What ran

- Current build: `8443166bacb002abb3f6103cb5410c693c9e14f0` (`legion/LINUX-3830`, pull request #9463).
- Earlier build: `bd820770ac4475b2a67483b2efa509722a8e97ec` (#8766's head), built by `packages/envoy/scripts/build-dispatch-build.sh --commit`.
- Witness: `packages/envoy/cmd/dispatch/twobuild_writer_transition_test.go` from `d1f80bc1` (SHA-256 `cb8c2b00d659d91a767b0fc36339c3dccfb6e147d686b8d32736cdfcd0b368b5`), copied into the current checkout.
  This commit's change-marker lookup also reads `pmdoc/testdata/corpus-display/`, where the current build holds `lists-after-indented-code.md`.
- Inputs: schema v3 file `../witness-inputs-v3/witness-inputs.json` (SHA-256 `c88e3bbd21ceb21de48002b29bceaf1ce025c812553277e7bd74098e3d4e4496`). The run captured `current_writings` again at `8443166b` (`writings-current-8443166b.jsonl` in the archive) and replaced only that field, giving the file it read, `inputs/witness-inputs.json` (SHA-256 `7c7f3e1cf760d20099b65eec904db8c8e48cadba1fc7cc4088133ed6b4a9fdf9`, `inputs/input-provenance.json`), split into 4 shards of 15, 15, 15 and 14 inputs.
- Bundle: `gs://theorem-build-io/in/linux/LINUX-3830/witness-d1f80bc1-8443166b.tar.gz`, generation `1797233175374471`, SHA-256 `cf15081786ac4650336417831209fded36508e71c70898f126b2959814035bf9` (`../../witness-d1f80bc1/` in the parent's scratch holds its sources: `run.sh`, `run.py`, `prepare-inputs.py`, `summarize.py`, `manifest.json`).
- Job: run `20261214T072618Z-8443166bacb0-6705` in `builds-linux`, class `build-nosandbox`, one pod; archive `gs://theorem-build-io/out/legion/20261214T072618Z-8443166bacb0-6705/artifacts.tar.gz`, generation `1797235008798756`, SHA-256 `629eced171d13bda69e1b9624f2db514a5071ba55c3f12c1e1d13fab970e18be`.

Every prerequisite step exited 0, including `go vet -tags twobuild ./cmd/dispatch`.
Both rows ran to the end in every shard and exited 1; `summary.json` says `complete: true`, `has_named_cell_skips: false`, `native_checks_passed: false`, and the configuration exit is 1.

## Result

Leaf cells: row A (`TestAWriterChangeCrossesWhileBothBuildsServe`) 37,032 pass and 17,863 fail; row B (`TestAWriterChangeCrossesACutover`) 15,179 pass and 5,820 fail; none skipped.
Row A's passes include 217 self-test leaves of the witness, under six groups (such as `version-baselines-select-and-retain-the-pre-deletion-version`), which `summary.json`'s `cell_counts` leave out.

`python3 witness-classify.py <archive>/out classes.json` sorts each failing cell by what its own output shows, and writes every cell's name under its class:

| Class | Row A | Row B | What the cell's output shows |
| --- | --- | --- | --- |
| earlier-writing-stored | 17,376 | 5,640 | The stored or read-back text holds the earlier build's writing of an input that the two builds write differently, and not the current build's. |
| refused | 420 | 180 | A build refused the other build's text: 300 `400 INVALID_MARKDOWN` and 90 `400 INVALID_OP` from the earlier build ("a list item reads back with spread false, not true" in 338, "a bullet list reads back with spread false, not true" in 52), and 210 CLI runs that exited 1 (90 the earlier build's CLI and 120 the current build's CLI, each against the earlier build's server). |
| settlement-not-owed | 67 | 0 | The restore route's precondition did not hold: "the room edit was never stored as owing a settlement, so the delete does not cross one". |

No failing cell falls in another class.
The run at `35c6abfc` (`../witness-run-35c6abfc/`) had three more: `other` (the four spread footnote inputs, written tight by both builds), `footnote-block-range` and `not-observed`. None appears here.

- **Genuine deletion controls.** Every cell of `genuine-deletion-by-room-update` (5,814) and `genuine-deletion-by-doc-edit` (4,446) passed, at both builds.
  So each input's `deleted` tree is what each build's real deletion produces.
- **Where the two builds write alike.** 29 of the 59 inputs are written with the same bytes by both builds. Their only failing cells are 40 restore cells of the `settlement-not-owed` class below.
  The other 30 differ only by the blank line that keeps a spread item spread (inside a quote, a `>` line): the current build writes it, the earlier build does not.
- **The current build's reads that fail.** 2,526 failing cells read the current build after it made the last write (`warm-current`: row A 1,326, row B 1,200). All are `earlier-writing-stored`: the current build stored and served the earlier build's tight text that the write handed it.
  The routes are whole-upload, block-replace, insert, new-spec, old-cli, rebuild-with-text and suggestion-accept (240 each), inline-cli (480), unchanged-reupload (240), byte-identical-replace (120) and restore (6). In 2,160 of them the copy sent to the current build names the earlier build's text (for example `earlier-live-text+…+current-version-download-to-current`); the other 366 are `through-current` copies of a document that already held it.
  The unchanged re-upload and byte-identical replace keep the earlier bytes. This is the surviving-old-copy case of LINUX-2406's shared decision (dispatch://LINUX-2406/comment/9d109ad9-aede-42eb-b4b8-ffc4fa312b8a). In the restore cells, the current build restored a version the earlier build's room had written (for example `-\n  2.\n  text\n\nWritten before the delete.\n` for `blank-nofence-top-ordered-inner`).
  The class is a text match: it says what was stored, not which build caused it.
- **The restore route.** 118 documents reached the restore route, one per input and copy. For 67, the pending-settlement row (`doc_settlements_pending`) was not found within the witness's 10-second wait after the room edit, so the witness stopped before the delete and the cell failed without measuring the crossing. For the other 51, the restore request was sent and its reads were graded.
  The 67 cover 53 inputs. With the edit made by the earlier build's room (`through-current`), 49 of 59 failed; with the edit made by the current build's room (`through-earlier`), 18 of 59.
  A diagnostic copy of the witness ran row A of shard 0 (run `20261214T081407Z-8443166bacb0-60b3`, archive `gs://theorem-build-io/out/legion/20261214T081407Z-8443166bacb0-60b3/artifacts.tar.gz`, SHA-256 `925e13b1dd9098ed4ab3b07067f1d034ab6ced69402db559f9ac27848313d05a`, as the job recorded it and as the downloaded copy hashes; not the witness of record). Its patch changes only the restore case: each log line reads the row once more, and after a miss it watches 15 s more before going on, so the failure path's timing differs. `restore-diagnosis/` holds its patch, its driver and its log lines, each giving ms since just before the dial and whether the row was there. There, 11 of 30 failed. In 19 the row was first seen 69-75 ms after that start, and all 19 then restored; the patch stops watching once it sees the row. In 10 failures no 20 ms poll saw the row in 25 s. In 1 a poll saw it at 69 ms and the next read, within 20 ms, found it gone, and it stayed gone to 25 s.
  LINUX-3425's implementer reports the same precondition failing in 3 of 52 restore attempts of its own pairing at d1f80bc1, and none at 83b87c20. [INFERENCE, theirs] A settlement timer that an earlier write armed clears the new mark. Their witness commit `d7629db3472385a5a6a82fff80b6fe4160911414` (witness SHA-256 `e08e3d330bd75f9e312eb1f700e208434c77c6e8609ad33cd33a18e621176408`) marks the room again after a miss and fails the cell only on a second miss; LINUX-3830's file runs again at that commit.

## Not shown

- A qualified witness commit (see the top).
- Which classes LINUX-2406's rollout route accepts. The classes above are measured outcomes, not a grading of them.
