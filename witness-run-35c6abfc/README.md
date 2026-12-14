# LINUX-3830's configuration of LINUX-3425's two-build writer witness, measured

Two builds of Dispatch served side by side, then one alone, and every write route of each wrote
every copy of LINUX-3830's 59 inputs; each cell is held to the input's authored tree.

- Current build: `35c6abfc82f7a08a3c7faf0069d9d4bcd23008f2` (legion/LINUX-3830, on #8766's head).
- Earlier build: `bd820770ac4475b2a67483b2efa509722a8e97ec` (#8766's head), built with
  `packages/envoy/scripts/build-dispatch-build.sh --commit`.
- Witness: `packages/envoy/cmd/dispatch/twobuild_writer_transition_test.go` from
  `17fa038b1437d9bb00e53545cd3ea037b6c3922c`, copied into the current checkout.
- Inputs: `witness-inputs-bd820770/witness-inputs.json` at evidence commit `2d591b7b`, split into
  4 shards by position (`shard-<k>/shard.json`).
- Driver: `run.sh` (each shard one builds-linux Job, `SHARD=<k> SHARDS=4`); `archives.txt` names
  each Job's run, the archive's storage generation and its SHA-256. The archives hold each row's
  `go test -json` output and every failing cell's output, and stay in the deployment's storage,
  linked from LINUX-3830's Dispatch comment.

Both rows ran to the end in every shard and exited 1 (`shard-<k>/status.txt`).
Leaf cells: row A (`TestAWriterChangeCrossesWhileBothBuildsServe`) 29,103 pass and 18,071 fail;
row B (`TestAWriterChangeCrossesACutover`) 10,153 pass and 5,776 fail; none skipped.

`classes.json` sorts every failing cell by what its own output shows (`witness-cats.py`, over the
cell names `witness-classify.py` parses):

| Class | Row A | Row B | What the cell's output shows |
| --- | --- | --- | --- |
| earlier-writing-stored | 15,002 | 4,784 | the stored or read-back text holds the earlier build's writing of an input that the two builds write differently |
| refused | 364 | 156 | the earlier build refused the current build's text: `400 INVALID_MARKDOWN`, "a list item reads back with spread false, not true" |
| other | 1,700 | 548 | the four spread footnote inputs: both builds wrote the item tight inside a footnote definition |
| footnote-block-range | 972 | 288 | the blocks read of a paragraph holding a footnote call, read from the block's own range without its definition |
| not-observed | 33 | 0 | rollback `unrelated-append`: no document the current build saved was left to append to |

The `other` class is a defect of the current build that this run found; `f33fb75c` fixes it.
