# The specifier pass's fixture

This directory is a small TypeScript tree for the specifier pass of a `file_rename` (`tools/moves/internal/transform/typescript.go`).
Rows 1 to 22 cover each form of relative specifier the pass reads, and rows 23 to 26 the endings and the `?…` suffixes a specifier writes.
Rows 27 and 28 are importers that are a `.tsx` and a `.mjs` file, rows 29 to 35 the kinds of file and directory a specifier names, and rows 36 to 38 where the importer sits.
Row 39 is a decoy, and rows 40 to 43 are the cases resolution decides: a pair of files beside each other, a missing `new URL` target, a tsconfig's `moduleSuffixes`, and a `.ts` file beside a `.json` file of its name.
The rows are scored on two moves of the tree: move F moves the file `src/shell/roving.ts`, and move D moves the directory `src/shell`.

Each row is one importer file that holds one specifier, and each importer is named after its row.
Row 39 is the exception: it holds no specifier.
`tsconfig.json` sets `module: ESNext`, `moduleResolution: Bundler`, `allowJs`, `resolveJsonModule`, `allowImportingTsExtensions`, `noEmit` and `jsx: preserve`, and includes `src`.
`suffixes/tsconfig.json` extends it and adds `moduleSuffixes: [".native", ""]`.
The other files are the targets that the rows name.

| Row | File | What it covers |
| --- | --- | --- |
| 1 | `src/app/row01.ts` | `import {x} from` |
| 2 | `src/app/row02.ts` | `import type` |
| 3 | `src/app/row03.ts` | a side-effect `import "…"` |
| 4 | `src/app/row04.ts` | `import defer * as` |
| 5 | `src/app/row05.ts` | `export {x} from` |
| 6 | `src/app/row06.ts` | `export type` |
| 7 | `src/app/row07.ts` | `export *` |
| 8 | `src/app/row08.ts` | `export * as` |
| 9 | `src/app/row09.ts` | `import()` |
| 10 | `src/app/row10.ts` | `import(…, { with: … })` |
| 11 | `src/app/row11.ts` | `import()` with a backtick literal |
| 12 | `src/app/row12.ts` | `import()` with an escaped literal, `"../shell/rov\u0069ng"` |
| 13 | `src/app/row13.ts` | `typeof import()` |
| 14 | `src/app/row14.ts` | `import("…").T` |
| 15 | `src/app/row15.ts` | `import x = require()` |
| 16 | `src/app/row16.js` | `require()` in a `.js` file |
| 17 | `src/app/row17.cjs` | `require()` in a `.cjs` file |
| 18 | `src/app/row18.ts` | `require()` in a `.ts` file |
| 19 | `src/app/row19.ts` | `new URL("../shell/roving.ts", import.meta.url)` |
| 20 | `src/app/row20.ts` | the same `new URL` with `#top` |
| 21 | `src/app/row21.ts` | `new URL("../shell/", import.meta.url)`, a directory |
| 22 | `src/app/row22.ts` | `mock.module()` |
| 23 | `src/app/row23.ts` | a `.js` ending for the `.ts` file |
| 24 | `src/app/row24.ts` | a `.ts` ending |
| 25 | `src/app/row25.ts` | `import … "…roving.ts?raw"` |
| 26 | `src/app/row26.ts` | `import("…roving.ts?case-1")` |
| 27 | `src/app/row27.tsx` | an importer that is a `.tsx` file with JSX |
| 28 | `src/app/row28.mjs` | an importer that is a `.mjs` file |
| 29 | `src/app/row29.ts` | an extensionless specifier of a `.tsx` file, `src/shell/widget.tsx` |
| 30 | `src/app/row30.ts` | a directory, which names `src/shell/index.ts` |
| 31 | `src/app/row31.ts` | the directory with a trailing `/` |
| 32 | `src/app/row32.ts` | an explicit `/index` |
| 33 | `src/app/row33.ts` | a `.css` file |
| 34 | `src/app/row34.ts` | an `.svg` file with `?raw#top` |
| 35 | `src/app/row35.ts` | a `.json` file with `with { type: "json" }` |
| 36 | `src/shell/row36.ts` | a file under `src/shell`, which moves with D, that imports a file outside it |
| 37 | `src/core/row37.ts` | an importer next to F's destination |
| 38 | `scripts/row38.ts` | an importer outside the tsconfig's `include` |
| 39 | `src/app/row39.ts` | the decoy: a comment and a plain string that look like a specifier, and no specifier |
| 40 | `src/ambiguous/row40.ts` | `./foo`, which TypeScript resolves to `foo.ts` and Bun to `foo.tsx`, beside each other |
| 41 | `src/app/row41.ts` | a `new URL` whose target is missing from the tree |
| 42 | `suffixes/row42.ts` | `./foo` from an importer whose own tsconfig sets `moduleSuffixes`, with `foo.ts` and `foo.native.ts` |
| 43 | `src/pair/row43.ts` | the `./rig-world` shape: `./pair`, with `pair.ts` and `pair.json` |

`legion-carry specifiers` prints what the specifier pass reads in this tree and where it resolves each specifier.
Run it from the repository's root on a commit that holds this directory:

```bash
go -C tools run ./moves/cmd/legion-carry specifiers -C "$PWD" HEAD -- tools/moves/internal/transform/testdata/specifiers
```

Each line it prints has this directory as a prefix on every path.

`expected.jsonl` is what the command prints for this directory committed at the root of a repository, so its paths are relative to this directory.
`TestSpecifiersPrintsTheFixturesResolutions` (`tools/moves/cmd/legion-carry/specifiers_test.go`) copies this directory into a scratch git repository, commits it, and runs the command.
The test requires the output to equal `expected.jsonl` byte for byte.
`go -C tools test ./moves/cmd/legion-carry -run TestSpecifiersPrintsTheFixturesResolutions -update` writes the output again.
Read each changed line before you commit it.
Biome does not format this directory (`biome.json`), because `expected.jsonl` holds byte offsets into these files.
The tsc report reads neither tsconfig (`tscExcluded` in `tools/quality/internal/tools/tsc.go`), because the rows name missing and ambiguous files on purpose.
