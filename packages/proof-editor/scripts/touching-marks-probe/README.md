# Touching and nested marks probe

The probe writes 24,058 paragraphs of touching and nested strong, emphasis and strikethrough marks with each of Dispatch's three Markdown writers, reads each Markdown back with both readers, and compares each reading with the paragraph.
It checks that the writers keep the text and every mark whatever character stands where two marks meet.
The paragraphs come from a fixed seed, so a run at any commit writes the same paragraphs, and two commits' runs compare tree for tree.

The writers are Go's `pmdoc.Render`, the headless engine's `serializeMarkdown` and the live editor's `getMarkdown()`.
The readers are the browser engine's `parseMarkdown` and Go's `pmdoc.Parse`.

## The trees

`gen-trees.ts` writes the trees as a JSON array, each `{name, block, doc, params}`.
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
The junction characters are the list `C` at the top of the script.
The random shapes draw from a copy of CPython's `random.Random(8766)`, so the trees are the ones the counts below were measured over.

`bun gen-trees.ts <out>/trees.json` prints `24058`, and the file it writes has this sha256:

```text
848ee0ddbbabf9f5fbeb0cdfb54070344f5f5c4dd5f24e51d980395adc86854d
```

A file with another sum holds other trees, and its counts do not compare with the ones below.

## A scratch copy

The writers run at the commit a scratch copy holds, so one checkout of this probe runs against any commit.
The copy takes the three packages the writers and readers build from, and the dependencies a checkout of the repository installed with `bun install`:

```bash
copy=$(mktemp -d)
git -C <clone> archive <commit> packages/proof-editor packages/envoy packages/contracts | tar -x -C "$copy"
cp <clone>/package.json "$copy/"
ln -s <checkout>/node_modules "$copy/node_modules"
ln -s <checkout>/packages/proof-editor/node_modules "$copy/packages/proof-editor/node_modules"
```

The runners copy their test files into the copy, under `packages/envoy/internal/dispatch/pmdoc/` and `packages/proof-editor/tests/touching-marks-probe/`, and remove them when they end.
A runner refuses to start where one of those files already exists.

## Running it

Run the commands from this directory, one at a time.
Every output goes to a directory `<out>` outside this one, which each command takes; nothing is written here.
Each command the runners start has a timeout of 175 s, so that none runs past three minutes on a shared machine.
On a machine with two CPUs, `run-writers.sh` takes about two and a half minutes for one commit, `run-readers.sh` about two minutes for two labels (the engine's read grows with the number of labels, about 50 s a label), and the other steps a few seconds each.

1. `bun gen-trees.ts <out>/trees.json` writes the trees and prints `24058`.
   Check the file's sha256 against the one above.
   `run-writers.sh` writes the trees itself when `<out>` has none, and prints their sha256.

2. `runner/run-writers.sh <copy> <label> <out>` writes every tree with the three writers at the copy's commit.
   `<label>` names the commit, such as `head`, `prev` or `main`.
   Without `<out>`, the script makes a fresh directory with `mktemp -d` and prints its path.

   - `<out>/go-<label>.json`: `pmdoc.Render`'s Markdown of each tree, through `runner/touching_marks_probe_test.go.txt`, which the script copies into `pmdoc/` as a Go test file.

   - `<out>/js-<label>-<from>.json`, 8,000 trees a file: through `runner/writers.probe.ts`, which the script copies into the copy's `tests/` as a Bun test file.
     Each entry has `built` (the headless engine's tree), `headless` (`serializeMarkdown`), `live` (`getMarkdown()`) and `liveHeld` (the live editor's tree).

   Run it once per commit, with the same `<out>`.

3. `bun collect.ts <out> <label>...` writes `<out>/allmd.json`, every writer's Markdown at every label, and `<out>/allmd-index.json`, where each writer's and label's Markdown starts.

4. `runner/run-readers.sh <copy> <out>` reads every Markdown of `allmd.json` with both readers at the copy's commit.
   It writes `<out>/engine-read.json` (`parseMarkdown`, through `runner/reader.probe.ts`) and `<out>/go-read.json` (`pmdoc.Parse`).

5. `bun compare.ts <out> <head> [<base>]` compares each reading with the tree the head's headless engine builds.
   For each writer and reader it prints the failing trees at each label, the head's failures by kind (`backslash-ref`, `surrogate-ref`, `mark-lost-literal`, `marks`, `text-other`, `structure`) and by shape, the head's failures outside the exceptions, and, given a base, the regressions and fixes against it.
   It writes `<out>/failures-<head>.json` and exits 1 when the check fails.

For example, with copies of a pull request's head and of `main`:

```bash
out=$(mktemp -d)
runner/run-writers.sh "$head_copy" head "$out"
runner/run-writers.sh "$main_copy" main "$out"
bun collect.ts "$out" head main
runner/run-readers.sh "$head_copy" "$out"
bun compare.ts "$out" head main
```

## The check

A tree reads back when a reader's paragraph has exactly the text and the marks of the tree the headless engine at `<head>` builds: the same characters, and each mark's type over the same range.
The trees put no U+0020 inside a mark, so no tree of this set takes the second exception below.
`compare.ts` exits 1 when either holds:

- At the head, a writer's Markdown of a tree reads back wrong in a reader, outside the exceptions below.

- Given a base, a tree whose Markdown from a writer reads back in both readers at the base reads back wrong in either reader at the head.
  No exception applies here.

The exceptions:

- A tree whose text holds U+000B or U+0085 may lose its marks, so long as each U+000B and U+0085 of the tree is still in the reading's text and the text holds no U+FFFD.
  `compare.ts` counts these trees apart, and prints how many of the regressions among them keep their text and each that does not.

- For the live and headless writers only, a reading whose one difference is a U+0020 at a mark's start or end that the reading leaves outside the mark, where Milkdown's serializer puts it.
  Go's writer keeps each mark's exact range.

## Counts measured over all 24,058 trees

Each cell is the number of trees that read back wrong, with the count that leaves out the trees holding U+000B or U+0085 in parentheses.

| Writer and reader | 1be457cb | main 69dae624 |
| --- | --- | --- |
| Go's writer, engine | 2962 (73) | 10402 (6797) |
| Go's writer, Go | 4018 (6) | 9136 (4778) |
| headless, engine | 2783 (51) | 11721 (7661) |
| headless, Go | 4849 (49) | 11916 (6773) |
| live, engine | 2783 (51) | 18844 (13742) |
| live, Go | 4849 (49) | 18689 (13181) |

Regressions of 1be457cb against main (the trees that read back wrong at 1be457cb and read back at main), per writer and reader:

| Writer | engine | Go |
| --- | --- | --- |
| Go's writer | 6 | 2 |
| headless | 48 | 2 |
| live | 25 | 3 |

Most of these hold U+000B or U+0085.
The ones without:

- Go's writer: 4 trees of `D link` with U+FEFF, and `F 4957`.

- Headless writer: `C mid E_>D`, `C mid E_>S_`, `F 1152`, `F 1325`, `F 3996` and `F 5867`.

- Live writer: `F 1520`, `F 2317` and `F 5867`.

The kinds of 1be457cb's failures without U+000B or U+0085, for the headless and the live writer read by the engine:

| Kind | Trees |
| --- | --- |
| `backslash-ref` | 40 |
| `surrogate-ref` | 5 |
| `mark-lost-literal` | 5 |
| `text-other` | 1 (`F 4410`, a leading U+FEFF the engine drops) |

`bun compare.ts <out> 1be457cb main`, with `1be457cb` and `main` as the labels, exits 1.
At 1be457cb, 279 writings read back wrong outside the exceptions: every failing tree without U+000B or U+0085 above (73 + 6 + 51 + 49 + 51 + 49), while each failing tree with U+000B or U+0085 keeps its U+000B and U+0085.
And 23 trees read back in both readers at main and not at 1be457cb: 6 of Go's writer, 15 of the headless writer and 2 of the live writer.
