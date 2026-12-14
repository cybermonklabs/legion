# LINUX-3830's witness input file, schema v3, with real-deletion controls

`witness-inputs.json` is LINUX-3830's input file for LINUX-3425's two-build writer witness, to [schema v3](dispatch://LINUX-3425/artifact/witness-input-schema-md@v3) (content `sha256:3f03a5955c59931d912217517e01192a4873937f1be83bf96e5f73198796bc5c`).
Its 59 inputs, their seeds, expected trees and earlier and current writings are byte-for-byte those of `../witness-inputs-f33fb75c/witness-inputs.json`; only the members below are added, to 57 inputs.

## The deletion controls

LINUX-3830's architect decided, by Envoy at 06:57Z and 07:01Z on 2026-12-14, to put real-deletion controls on our inputs, as LINUX-2406's architect asks the shared witness for results "with the unchanged re-upload and real-deletion controls" (dispatch://LINUX-3832/comment/aa2a92c3-e345-46d9-9ae6-82fb3a666e2a).

- In each of the 57 inputs whose seed holds a sublist ending in an empty item, the deletion removes that sublist and the paragraph after it, as two adjacent blocks (`delete` is the sublist's path, `delete_count` 2), through both the room-update and the doc-edit route. Deleting the sublist alone would leave an item whose first paragraph is empty, LINUX-3425's class, which neither bd820770 nor our head writes, so every deletion read would fail for LINUX-3425's cause.
- `deleted` is the seed without those two blocks. Where the parent item was spread (26 inputs), a one-paragraph item cannot show spread, so `deleted` holds it tight and `room_deleted` keeps the room's spread, as LINUX-3425's `class-spread` input does.
- `deletion_version` is `deleted` for bd820770 and for 8443166b in all 57: each build writes different bytes after the deletion than before it.
- `version_baselines` are keyed by the full commits bd820770 and 8443166b, each from that build's own capture: `markdown` is its Go `Render` of the seed, and `expected` its own `Parse` of that writing, with the block ids `Parse` mints removed, as the seeds hold none but the typed blocks' own. There is no `carrying` entry: the witness finds our change marker only under `pmdoc/testdata/corpus/` until LINUX-3425's next witness commit also reads `corpus-display/`.

`assemble-v3.py` makes both `authored-deletions.json` (with `authored`) and this file (with `file`) from the frozen file and the two captures, and refuses a capture whose post-deletion reading is not `deleted`; run again, it gave the same bytes. `tree-check.md` records the independent check of the hand-written trees.

## The capture run

Run `20261214T070749Z-8443166bacb0-b057`, checkout 8443166b with bd820770 as its second tree, archive `gs://theorem-build-io/out/legion/20261214T070749Z-8443166bacb0-b057/artifacts.tar.gz`, generation `1797232578923979`, SHA-256 `0698752fc6925bf247d59eaca8375aa53c1bd6e7deeb61d5a113399a22c27156` (`capture/artifacts.tar.gz`). Its first pod stopped during the earlier build's capture; the second ran every step to exit 0 (`capture/capture.client.log.attempts`). It ran `zz_witness_deletion_test.go` in each tree after building that tree's engine bundle, over `deletion-inputs.jsonl`.

- Both builds read their writing of the room after the deletion as `deleted`, in all 57 inputs, and write the same bytes for it (an empty item: `-` after the fenced code or at the top).
- Each build's Go `Render` of the seed equals that build's headless writing already in the file, in all 57.
- Our head's `Parse` reads bd820770's seed writings as bd820770's own `Parse` does, in all 57, so the witness, which reads a baseline with the checkout's pmdoc, reads each bd820770 baseline as its `expected`.
- bd820770's writing of the seed reads back as the seed in 27 inputs and loses the item's spread in the other 30, the inputs whose two writings differ only by the blank line. Our head's reads back as the seed in all 57.

No witness run has used this file yet. It waits for LINUX-3425's tested witness commit.

## The intent case, analysis only

A person can make the outer item tight on purpose by uploading the text without the blank line. In the 30 inputs where bd820770's writing differs from the current writing only by the blank line, those bytes are exactly bd820770's writing of the spread tree, so the witness cannot tell that genuine edit from an unchanged re-upload of the old copy: top, top-ordered-inner, bullet-item, ordered-item, footnote, typed, typed-in-quote, their seven -nocode forms, written-with-blank-after-fence, written-with-blank, and the blank-* and blank-nofence-* forms of top, top-ordered-inner, bullet-item, ordered-item, footnote, typed and typed-in-quote. In the other 29 the two builds write the same bytes, so there is nothing to tell apart. This is the intent question of dispatch://LINUX-2406/comment/9d109ad9-aede-42eb-b4b8-ffc4fa312b8a; no tree or run is added for it.

## The change marker's limit

`change_marker` names `lists-after-indented-code.md`, which our heads hold in `pmdoc/testdata/corpus-display/`. The witness at 83b87c20 looks only in `corpus/` (`twobuild_writer_transition_test.go:773`), so it treats every build as lacking our change. The bd820770 to head pairing and a self-pair at our head grade correctly, since the exemptions also need `!run.self` and our baselines are keyed by full commit. A pairing whose earlier build is another commit carrying our change would not. No rollback row of our configuration uses our head as the earlier build: both test functions roll back to the earlier build, which our configuration builds only from bd820770. LINUX-3425's implementer is making the lookup also read `corpus-display/` in its next witness commit, which our shards will pin.
