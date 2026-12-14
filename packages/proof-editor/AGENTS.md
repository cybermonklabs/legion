# @legion/proof-editor

Dispatch's document editor.
`ARCHITECTURE.md` holds its modules, its consumers and the rules that keep the code copied from the fork apart from legion's own.
`docs/copied-files.md` says which files are copies and how they may change;
`docs/upstream.md` says how the fork's modules are pinned and resolved, and names each editor and parser patch with the rows that fail without it.

## Rules

- Biome lints and formats every file under `packages/proof-editor/src`.

- Bumping a package that one of the root `package.json`'s `patchedDependencies` patches means redoing its patch;
  a new micromark must also keep the tokenizer's `_closeFlow` and `resolveAll`, which `src/directive-container.ts` relies on.

- React and the editor stack (`prosemirror-*`, `yjs`, `y-prosemirror`, `y-protocols`, `@milkdown/*`) take one range each from the root `package.json`'s `catalog`, and every workspace declares them as `catalog:`:
  a bump changes the catalog alone, and a new package of the stack joins the catalog before a workspace declares it.

- `maxBlockNesting` in `src/block-nesting.ts` equals `maxNesting` in `packages/envoy/internal/dispatch/pmdoc/nesting.go`; change both together.

## Tools run by hand

- `bun run lint`, run in `packages/proof-editor`, checks the package with Biome (`bunx biome check .`, the package script).

- `bun run parity-fuzz`, run in `packages/proof-editor`, compares this package's markdown engine with the unpatched packages, which are its oracle, in two domains.
  The oracle also carries the one correctness fix of the patches, micromark's pull request 273, from `scripts/parity-oracle/`, and the run refuses a workspace or an oracle without it.
  In the dependency domain, the patched dependencies must give each document's complete expected reading: the HTML, micromark events (kind, type and positions) and mdast tree that the unpatched packages give, also once remark-inline-links has run.
  Where an unquoted attribute value holds a `/` after its first character, that reading is the unpatched packages' reading of the document with each such `/` spelled as an ordinary value character, as `micromark-core-commonmark`'s CommonMark 0.31.2 correction reads it, with upstream's HTML block selection kept.
  In the effective-engine domain, the grammar the runtime registers, `htmlFlowStrict` among it, must give each generated later-slash construction its complete expected reading: the same spelling read by the unpatched packages with the runtime's extensions.
  Hand-written HTML holds each sentinel of both domains, such as a first-line `<img src=img/a.png>` before a text line, `> a` before `<b>`, and `*a <b c=d/e f='*'> g*`, and a changed word of the fixed paragraph before each construction must fail in both.
  The document service's own read, the engine's strict read with a write's element budget that `pmdoc.Parse` and `pmdoc.ParseForWrite` make, must refuse each document whose reading the block-nesting bound changes.
  `--documents <n>` is how many documents each of the mixed and inline families generates (default 52,000).
  `--deep <n>` is how many documents the deep family generates (default 8,000).
  `--lazy <n>` is how many documents the lazy family generates (default 12,000).
  `--slash <n>` is how many later-slash constructions it generates (default 12,000).
  `--seed <n>` is the first seed (default 1).
  `--oracle <dir>` is where the unpatched packages live (default `proof-editor-parity-oracle` under `$TMPDIR`).
  `--before-merge <dir>` is a checkout of N, the commit a pull request merges onto, with its packages installed: N's runtime must then give each construction's uncorrected reading, and the head's runtime N's reading of the corrected spelling; a run after the merge needs no N.
  `--phase patches|all` picks how far the run goes (default `all`).
  `--phase patches` stops after the patch comparison, leaves the bound uninstalled and reads no effective engine, for a run against a mutated dependency tree.
  It needs a network to install the unpatched packages under the oracle directory, unless a tree at the same versions is already there.
  The installer pins each resolved reading dependency, including transitive and installed optional or peer dependencies, to the version this workspace resolves.
  Before comparison, the guard refuses any different oracle dependency version, naming the package and both versions.
  It also requires every optimization marker in the workspace and none in the oracle, including a reference with only one optimized source file.
  It needs `curl` and a network to download the CommonMark examples into `$TMPDIR`, unless an earlier run left them there.

- The touching-marks probe, run in `packages/proof-editor`, writes 24,058 paragraphs of touching and nested strong, emphasis and strikethrough marks from a fixed seed with Go's writer and both browser writers at the commit a scratch copy holds, and reads each back with both readers.
  Two smaller fixed sets hold marks beside U+0085, U+000B or a symbol outside the Basic Multilingual Plane.
  `bun scripts/touching-marks-probe/gen-trees.ts <out>/trees.json` writes the paragraphs, and `gen-u0085-trees.ts` and `gen-first-set.ts` write the smaller sets likewise.
  `bash scripts/touching-marks-probe/run.sh writers <copy> <label> <out> [<set>]` writes one set at one commit, where `<set>` is `trees` (the default), `u0085-trees` or `first-set`, and `bash scripts/touching-marks-probe/run.sh readers <copy> <out>` reads what `bun scripts/touching-marks-probe/collect.ts <out> <label>...` gathered.
  `bun scripts/touching-marks-probe/compare.ts <out> <head> [<base>]` holds each reading to its paragraph, and exits 1 when the check fails.
  `docs/touching-marks-probe.md` says how to make the copy, what each step writes and what the check allows.
