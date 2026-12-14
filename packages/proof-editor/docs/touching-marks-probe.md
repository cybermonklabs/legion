# Touching and nested marks probe

The probe writes 24,058 paragraphs of touching and nested strong, emphasis and strikethrough marks with each of Dispatch's three Markdown writers, reads each Markdown back with both readers, and compares each reading with the paragraph.
It checks that the writers keep the text and every mark whatever character stands where two marks meet.
The paragraphs come from a fixed seed, so a run at any commit writes the same paragraphs, and two commits' runs compare tree for tree.
Two smaller sets, enumerated without random numbers, hold marks beside U+0085, U+000B or a symbol outside the Basic Multilingual Plane, and run through the same writers, readers and check.

The writers are Go's `pmdoc.Render`, the headless engine's `serializeMarkdown` and the live editor's `getMarkdown()`.
The readers are the browser engine's `parseMarkdown` and Go's `pmdoc.Parse`.

## The trees

`scripts/touching-marks-probe/gen-trees.ts` writes the trees as a JSON array, each `{name, block, doc, params}`.
`doc` is a ProseMirror document's JSON, and `block` is the block the paragraph stands in: none, a list item or a quote.
The shapes are:

- `A`: two touching marks over every pair of kinds and junction characters.
  `A'` adds characters outside the marks.

- `B`: three touching marks.
  `B2`: three touching marks whose middle mark covers one character.

- `C`: one mark nested in another at the start, the end or the middle.

- `D`: two touching marks in a link, beside inline code, around a hard break, in a list item or in a quote.

- `F`: 6,000 random runs.

The kinds are S\* and S\_ (strong held with `*` or `_`), E\* and E\_ (emphasis likewise) and D (strikethrough).
The junction characters are the list `C` in the script.
The random shapes draw from a copy of CPython's `random.Random(8766)`, so separate runs produce the same trees.

`bun scripts/touching-marks-probe/gen-trees.ts <out>/trees.json`, run in `packages/proof-editor`, prints `24058`, and the file it writes has this sha256:

```text
848ee0ddbbabf9f5fbeb0cdfb54070344f5f5c4dd5f24e51d980395adc86854d
```

A file with another sum holds other trees, so its counts cannot be compared tree for tree with this inventory.

## The two-mark and first-set trees

Two smaller sets hold marks beside U+0085 (NEL), U+000B (VT) or a symbol outside the Basic Multilingual Plane, in every combination of a few fixed lists, where the seeded trees reach such junctions only at random.
Neither draws random numbers: each generator enumerates its lists in a fixed order, so every run writes the same trees in the same order.
Each writes `{name, block, doc, params}` entries as `gen-trees.ts` does, over the same kinds, and `params.shape` names each tree's shape.

- `scripts/touching-marks-probe/gen-u0085-trees.ts` writes 1,050 trees, each a paragraph of `x`, two touching marks over two words, and `y`, with U+0085 or U+000B right before the marks, right after them, or on both sides.
  The marks are every ordered pair of kinds, a kind with itself among them.
  The words are `d` then `e`, `d` then `ef`, `de` then `f`, `d` then `!`, `!` then `e`, `d` then U+1F600, and U+1F600 then `e`: one or both are one character.
  A tree's name is `C4 <before|after|both> <NEL|VT> <first>|<second> <word>|<word>`, and its shape is `C4 before`, `C4 after` or `C4 both`.

- `scripts/touching-marks-probe/gen-first-set.ts` writes the first set's 2,231 trees.
  Its shapes are `R3`, a symbol outside the Basic Multilingual Plane alone between two marked runs, with `R3c` (three runs) and `R3n` (nested in an outer mark); `L2 <variant>`, a mark that opens or closes on U+000B or U+0085 in or around a link; and `C3 <variant>`, a chain after a mark beside U+0085 or U+000B.
  Its 400 trees of the shape `C3 touching` are `x`, a first mark over one of eight words such as `~a~`, `*a*` or `a\`, a lone U+0085 or U+000B, a second mark over `d`, strong over `e`, and `y`.
  `compare.ts` counts each shape apart (step 5 below), so these 400 read apart from the rest of the set.

`bun scripts/touching-marks-probe/gen-u0085-trees.ts <out>/trees.json`, run in `packages/proof-editor`, prints `1050`, and the file it writes has this sha256:

```text
d0449e4a5857e53178be4f27810b8bac6f834f6fe4610ee79654cf746a613aca
```

`bun scripts/touching-marks-probe/gen-first-set.ts <out>/trees.json`, run in `packages/proof-editor`, prints `2231`, and the file it writes has this sha256:

```text
2fdbd144f43f1f8c3a22bba81d1b04fef7aac7b4b34c92d06fc59b82344a69ee
```

These trees are a fixed input: a change to either generator that changes its file's sum makes its counts incomparable with earlier runs.

## A scratch copy

The writers run at the commit a scratch copy holds, so one checkout of this probe runs against any commit.
The copy takes the commit's root `package.json` and the three packages the writers and readers build from, and the dependencies a checkout of the repository installed with `bun install`:

```bash
copy=$(mktemp -d)
git -C <clone> archive <commit> package.json packages/proof-editor packages/envoy packages/contracts | tar -x -C "$copy"
ln -s <checkout>/node_modules "$copy/node_modules"
ln -s <checkout>/packages/proof-editor/node_modules "$copy/packages/proof-editor/node_modules"
```

The linked `node_modules` resolve every package the editor imports in the checkout, not in the copy: the browser writers and reader read the checkout's `@legion/contracts` and third-party packages (the forked editor's tarball among them), whatever the commit.
The Go writer and reader build from the copy's `packages/envoy`, with their third-party modules from Go's module cache.
At a commit whose `pmdoc` reads and writes through the editor's engine (`packages/envoy/internal/dispatch/mdengine`), the Go writer and reader run the engine's bundle, which no commit holds and Go's build embeds.
`run.sh` builds it into the copy with `packages/envoy/scripts/markdown-engine.sh` before each `go test`, from the copy's editor sources and the checkout's packages, and leaves it there for the next run.
That build needs cgo and the pinned clang, set as `README.md`'s "Development" section gives them.
At a commit from before the engine, the script does nothing.

`scripts/touching-marks-probe/run.sh` copies its runners from `tests/fixtures/touching-marks-probe/` into the copy, under `packages/envoy/internal/dispatch/pmdoc/` and `packages/proof-editor/tests/touching-marks-probe/`, and removes them when it ends.
It refuses to start where one of those files already exists.

## Running it

Run the commands from `packages/proof-editor`, one at a time.
Every output goes to a directory `<out>` outside the repository, which each command takes; nothing is written into the checkout.
Each `go test` and `bun test` that `run.sh` starts has a timeout of 175 s, so that none runs past three minutes on a shared machine.
On a machine with two CPUs, `run.sh writers` takes about two and a half minutes for one commit, `run.sh readers` about two and a half minutes for three labels (the engine reads 50,000 Markdowns a `bun test`, about 30 s each), and the other steps a few seconds each.

1. `bun scripts/touching-marks-probe/gen-trees.ts <out>/trees.json` writes the trees and prints `24058`; `gen-u0085-trees.ts` and `gen-first-set.ts` write the two smaller sets likewise.
   Check the file's sha256 against the one above.
   `run.sh writers` writes the trees itself when `<out>` has none, and prints their sha256.

2. `bash scripts/touching-marks-probe/run.sh writers <copy> <label> [<out> [<set>]]` writes every tree of one set with the three writers at the copy's commit.
   `<label>` names the commit, such as `head`, `prev` or `main`.
   `<set>` names the set by its generator `gen-<set>.ts`: `trees` (the default), `u0085-trees` or `first-set`.
   Without `<out>`, the script makes a fresh directory with `mktemp -d` and prints its path.
   Where `<out>` holds a `trees.json` already, the script refuses to run unless the set's generator writes that file byte for byte, so give each set an `<out>` of its own.

   - `<out>/go-<label>.json`: `pmdoc.Render`'s Markdown of each tree, through `tests/fixtures/touching-marks-probe/touching_marks_probe_test.go.txt`, which the script copies into `pmdoc/` as a Go test file.

   - `<out>/js-<label>-<from>.json`, 8,000 trees a file: through `tests/fixtures/touching-marks-probe/writers.probe.ts`, which the script copies into the copy's `tests/` as a Bun test file.
     Each entry has `built` (the headless engine's tree), `headless` (`serializeMarkdown`), `live` (`getMarkdown()`) and `liveHeld` (the live editor's tree).

   Run it once per commit, with the same `<out>` and `<set>`.

3. `bun scripts/touching-marks-probe/collect.ts <out> <label>...` writes `<out>/allmd.json`, every writer's Markdown at every label, and `<out>/allmd-index.json`, where each writer's and label's Markdown starts.

4. `bash scripts/touching-marks-probe/run.sh readers <copy> <out>` reads every Markdown of `allmd.json` with both readers at the copy's commit.
   It writes `<out>/go-read.json` (`pmdoc.Parse`) and `<out>/engine-read.json` (`parseMarkdown`, through `tests/fixtures/touching-marks-probe/reader.probe.ts`).
   The engine reads 50,000 Markdowns a `bun test`, whatever the number of labels, and the script joins the parts into `engine-read.json`.

5. `bun scripts/touching-marks-probe/compare.ts <out> <head> [<base>]` compares each reading with the tree the head's headless engine builds.
   For each writer and reader it prints the failing trees at each label, the head's failures by kind (`backslash-ref`, `surrogate-ref`, `mark-lost-literal`, `marks`, `text-other`, `structure`) and by shape, how many of the head's failing trees with U+000B or U+0085 the check excuses and each it refuses, the head's failures outside the exceptions, and, given a base, the regressions and fixes against it.
   For each writer it prints how many trees read back in both readers at each label, in all and for each `params.shape`.
   It writes `<out>/failures-<head>.json` and exits 1 when the check fails.

For example, with copies of a pull request's head and of `main`:

```bash
cd packages/proof-editor
out=$(mktemp -d)
bash scripts/touching-marks-probe/run.sh writers "$head_copy" head "$out"
bash scripts/touching-marks-probe/run.sh writers "$main_copy" main "$out"
bun scripts/touching-marks-probe/collect.ts "$out" head main
bash scripts/touching-marks-probe/run.sh readers "$head_copy" "$out"
bun scripts/touching-marks-probe/compare.ts "$out" head main
```

The two smaller sets run the same way, each into an `<out>` of its own:

```bash
cd packages/proof-editor
for set in u0085-trees first-set; do
  out=$(mktemp -d)
  bash scripts/touching-marks-probe/run.sh writers "$head_copy" head "$out" "$set"
  bash scripts/touching-marks-probe/run.sh writers "$main_copy" main "$out" "$set"
  bun scripts/touching-marks-probe/collect.ts "$out" head main
  bash scripts/touching-marks-probe/run.sh readers "$head_copy" "$out"
  bun scripts/touching-marks-probe/compare.ts "$out" head main
done
```

## The check

A tree reads back when a reader's paragraph has exactly the text and the marks of the tree the headless engine at `<head>` builds: the same characters, and each mark's type over the same range.
No tree of the three sets puts a U+0020 inside a mark, so none takes the second exception below.
`compare.ts` exits 1 when either holds:

- At the head, a writer's Markdown of a tree reads back wrong in a reader, outside the exceptions below.

- Given a base, a tree whose Markdown from a writer reads back in both readers at the base reads back wrong in either reader at the head.
  No exception applies here.

The exceptions:

- A tree whose text holds U+000B or U+0085 passes in a reader when both of these hold:

  1. Each U+000B and U+0085 reads back as itself, and no U+FFFD appears.

  2. The only differences from the tree are marks whose delimiter run stands right beside a U+000B or U+0085: the character before the mark, its first or last character, or the character after it is one.
     Such a mark may be lost, with its delimiter characters (`*` or `_` for strong and emphasis, `~` for strikethrough) read as text where its delimiter runs stand: at its start, at its end, or where another mark inside it starts or ends, since a writer closes and reopens it there.
     Every other mark keeps its type and range, and every other character reads back as itself.

  So a lost mark elsewhere in the tree, a moved or split mark, a delimiter character that reads as text where no lost mark has a run, or any other change of the text fails.
  `compare.ts` checks this by trying every alignment of the reading's text with the tree's that inserts only such delimiter characters, and holding each mark of the reading to a mark of the tree through the alignment.
  It counts these trees apart, prints each it refuses with its writing and both readers' readings, and prints how many of the regressions among them keep their text and each that does not.

- For the live and headless writers only, a reading whose one difference is a U+0020 at a mark's start or end that the reading leaves outside the mark, where Milkdown's serializer puts it.
  Go's writer keeps each mark's exact range.


## Literal noncharacter junctions

A noncharacter such as U+FDD0 or U+1FFFE must remain literal: its numeric character reference reads as U+FFFD.
Where that prevents a joined delimiter run from turning between two marks, the writer can separate the runs with the other marker instead.
The fixed inventory above stays unchanged so that its digest and baseline comparisons remain usable.

`tests/writer-readback-repairs.test.ts`, in `touching marks keep a noncharacter's range without a replacement reference`, and Go's `TestTouchingMarksKeepANoncharacterWithoutExtendingItsMark` cover these junctions separately.
They check both strong/emphasis orders in a paragraph, a list item and a quote, including the literal character, each mark's exact range and a stable second write.
Run them with the before/after probe comparison: the targeted rows prove the repair, while the fixed inventory detects a loss of any earlier exact reading.

