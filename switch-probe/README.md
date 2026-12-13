# The write path at the engine switch, with micromark's pull request 273

The question (LINUX-3830's architect): at #8766's head, with pull request 273's hunk added to its
micromark patch, does each write of R1's 9 placements read back as its corrected tree with no
refusal?

Inputs: branch `legion/LINUX-3830.switch-probe` of cybermonklabs/legion. Its parent is
`be3e4ee2ad784ec87b9102a951642f9792a5b95f` (#8766's head, `legion/LINUX-3461`, at 18:14Z on
2026-12-13). Its commit changes `patches/micromark@4.0.2.patch` by the hunk alone (applied with
line offsets only), keeps the switch's own patch as
`packages/proof-editor/tests/zz-control-micromark@4.0.2.patch`, and adds two probes and the
script `packages/proof-editor/tests/zz-write-probe.sh` that runs them, once per patch:

- Go (`zz_write_probe_test.go`): `Parse`, `Render`, `Parse` of the rendering compared with
  `Node.Equal`, and `ParseForWrite`, all through the V8 engine (a cgo build with the LLVM image's
  clang, as `.github/actions/install-llvm` sets it up; the bundle built from the same checkout).
- Bun (`zz-write-probe.test.ts`): the headless engine's `parseMarkdown`, `serializeMarkdown` and
  the read-back; the live editor's `setMarkdown`, `getMarkdown` and a reload of what it wrote.

Each run's `status.txt` names the head and the sha256 of both micromark builds' `document.js`
and of `engine.js`; the corrected runs find the hunk's line in both builds and the control runs
find none.

- `run-e45e2aec/`: the 11 texts of `write-path/` and the corpus document
  `generated-indented-code-g22-g1471-round6.md`. Job `l3830-switch-probe`, run
  `20261213T181954Z-e45e2aecc9ef-cfd0`; its archive has sha256
  `a637b70b5c149c832a196d44a9dafc7b7357db1e0c86a90a302c04310314a802`, and the runner's pod log
  `b0fc6aca016d7f8f6acc5e9367bf5a9eebc3273685be57ac2609ebcf21b3cafa`.
- `run-69c83fc7/`: the same, plus the 8 refused shapes' texts without the indented code, and two
  texts written with a blank line after the empty item. Job `l3830-switch-probe2`, run
  `20261213T182504Z-69c83fc7622c-d343`; its archive has sha256
  `e30dc486b90b93f8f422bd13c013edb1e57b9daed0cb35d74edefa0ed4a5f46f`, and the runner's pod log
  `2d53013046f408e639ccb3ce91f009cfcaf074e669cff054a66de2d2fdefc956`.

Each run directory holds its archive's `out/` files as the Job wrote them (`SHA256SUMS` lists
them). The runner's pod log names the deployment's storage and cluster, so it stays beside the
archive in the deployment's storage; LINUX-3830's Dispatch comment that names this commit links
both, pinned to their generations.

## Results

With the hunk, 7 of the 9 placements (top, top with an ordered inner item, bullet item, ordered
item, footnote definition, typed block, typed block in a quote) read as the corrected tree, and no
writer writes that tree in a form that reads back: the headless writer, the live editor and the
server's `Render` all write `*\n  *\n  text` (with the containers' prefixes), whose outer item
reads back with spread false, not true. `ParseForWrite` refuses all 7; the live editor's reload of
what it wrote changes the outer item's spread. The two placements in a quote, micromark's two
cases and the corpus document read as corrected and write back. With the switch's own patch all
12 texts read as before and write back.

The same tree without indented code is refused the same way with both patches: the 8 no-code
texts but the quote are refused by `ParseForWrite` and change on the live reload, at the switch as
it stands. A text written with the blank line (`*\n  *\n\n  text`) reads as that tree too, and the
writer writes it back without the blank line, so it is refused as well. So the writer's form for
an item that holds an empty item and then a paragraph is the cause, at the switch as at `main`
(where Go's reader refuses that shape itself, `emptyItemEndsOuterItem`); the correction moves 7
placements from a reading every writer keeps into that tree.
