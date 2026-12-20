# lib/witness-closure.ts

The `overlay-closure` check of [`dispatch-witness-classes.sh`](../dispatch-witness-classes.md), run before install or build.
The exported `witnessClosure(src, harnessFiles, overlayFiles, readHarness, run, entryPatterns)` takes the reconstructed source root, both resolved file lists, a reader that supplies a harness file's bytes or `undefined`, the directory, relative to the source root, that the harness runs in, and the driver's entry patterns.
It returns sorted `closure` paths and `failures`, with no Git commands or output of its own.

The driver owns the overlay patterns and passes its spec, unit-test and proxy patterns as `entryPatterns`, regular expressions matched against whole paths.
The entry points are every overlay path matching one of those patterns and every overlay path containing `/testdata/`.
Bun's TypeScript or TSX scanner follows relative imports, re-exports, side-effect imports and literal dynamic imports, never package imports.
A relative specifier resolves to the path itself, then `.ts`, `.tsx`, `.js`, `.mjs` or `/index.ts`, preferring a file in the source tree and then a path in the harness list.
A literal relative `new URL(..., import.meta.url)` resolves against its file's directory.
It is followed when its path names a code file the harness runs, ending in an extension the scanner reads (`.ts`, `.tsx`, `.js` or `.mjs`) or in `.sh` or `.py`, or when its path contains `/testdata/` or ends in `/testdata`.
A URL that names a testdata directory or a directory inside one fails with `<file>: names the testdata directory <specifier>, whose files the check cannot compare`, since the check cannot compare the files the harness reads there.
It names a directory when its specifier ends in `/`, its target is a directory in the source tree, or a harness-list path starts with the target plus `/`.
A literal relative `readFileSync` read is followed when its path contains `/testdata/`, and resolves against the run directory, as Node resolves a relative file path against the working directory.
A followed URL or read is then looked up as an import is, and an unresolved one fails as an unresolved import does.
A reached TypeScript or JavaScript file is scanned for its own imports and URLs, and a reached shell or Python script is compared alone.
A URL is not followed when it names a directory outside testdata or a data file outside testdata, such as `pmdoc/schema/blocks.json`, which the harness reads from the source tree on purpose.
Nor is a URL whose path is a template literal, such as `./${name}`, since that path cannot be resolved without running the code.

Every reached file must exist in the harness and match its bytes in the reconstructed source.
A missing source file is still scanned from its harness bytes so its dependencies are checked too.
An unresolved import, followed URL or read, a URL that names a testdata directory or a directory inside one, a missing file in either tree or a byte difference fails the closure.
The harness list is `harness-files.txt`, written by the driver's source step.

```bash
DISPATCH_E2E_WITNESS_HARNESS_COMMIT=<commit> bun scripts/e2e/lib/witness-closure.ts \
  <src> <harness-files> <overlay-files> <out> <run-dir> <entry-pattern>...
```

The CLI reads the newline-delimited lists and supplies harness bytes through `git show` in the checkout containing this module.
`<run-dir>` is the directory, relative to `<src>`, that the harness runs in; the driver passes `packages/dispatch`, where `dispatch_driver_playwright` runs Playwright.
It requires `DISPATCH_E2E_WITNESS_HARNESS_COMMIT`, which the driver passes explicitly for this step.
It writes `<out>/harness-closure.txt`, prints `overlay-closure: N files`, and prints the sorted failures to stderr with exit `1` or confirms that every file of the witness specs' import closure is the harness commit's with exit `0`.
Missing CLI inputs exit `2` with usage.
The module needs only Bun and its built-in Node APIs, so the check runs before dependency installation.

`witness-closure.test.ts` checks temporary source and harness trees through the reader, without running Git against the repository.
It covers overlay-derived entries, import and data dependencies, relative reads resolved against the run directory rather than the module's, code files named by URL, shell and Python scripts compared without a scan, unfollowed directory, data and template-literal URLs, URLs that name a testdata directory or a directory inside one, cycles, differing and missing files, unresolved imports, unresolved literal testdata and code-file URLs and scanning a missing source file's harness dependencies.
The library's Bun test and typecheck targets include both files by glob, and the test imports the module directly.
The `.gitattributes` rules classify the module and test as TypeScript and this document as Markdown.
