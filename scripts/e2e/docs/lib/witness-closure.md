# lib/witness-closure.ts

The `overlay-closure` check of [`dispatch-witness-classes.sh`](../dispatch-witness-classes.md), run before install or build.
The exported `witnessClosure(src, harnessFiles, overlayFiles, readHarness)` takes the reconstructed source root, both resolved file lists and a reader that supplies a harness file's bytes or `undefined`.
It returns sorted `closure` paths and `failures`, with no Git commands or output of its own.

The entry points are every overlay path matching `packages/dispatch/e2e/concurrent-witness*.e2e.ts` or `packages/dispatch/e2e/__tests__/witness-*.test.ts`, and every overlay path containing `/testdata/`.
Bun's TypeScript or TSX scanner follows relative imports, re-exports, side-effect imports and literal dynamic imports, never package imports.
A relative specifier resolves to the path itself, then `.ts`, `.tsx`, `.js`, `.mjs` or `/index.ts`, preferring a file in the source tree and then a path in the harness list.
Literal relative testdata URLs through `new URL(..., import.meta.url)` and `readFileSync` reads use the same resolution and unresolved-import failure.
Non-testdata URLs are not followed.

Every reached file must exist in the harness and match its bytes in the reconstructed source.
A missing source file is still scanned from its harness bytes so its dependencies are checked too.
An unresolved import or testdata URL, a missing file in either tree or a byte difference fails the closure.
The harness list comes from the driver's existing `harness-files.txt`, not a second tree listing.

```bash
DISPATCH_E2E_WITNESS_HARNESS_COMMIT=<commit> bun scripts/e2e/lib/witness-closure.ts \
  <src> <harness-files> <overlay-files> <out>
```

The CLI reads the newline-delimited lists and supplies harness bytes through `git show` in the checkout containing this module.
It requires `DISPATCH_E2E_WITNESS_HARNESS_COMMIT`, which the driver passes explicitly for this step.
It writes `<out>/harness-closure.txt`, prints `overlay-closure: N files`, and prints the sorted failures to stderr with exit `1` or the existing success confirmation with exit `0`.
Missing CLI inputs exit `2` with usage.
The module needs only Bun and its built-in Node APIs, so the check runs before dependency installation.

`witness-closure.test.ts` checks temporary source and harness trees through the reader, without running Git against the repository.
It covers overlay-derived entries, import and data dependencies, cycles, differing and missing files, unresolved imports, unresolved literal testdata URLs and scanning a missing source file's harness dependencies.
The library's Bun test and typecheck targets include both files by glob, and the test imports the module directly.
The `.gitattributes` rules classify the module and test as TypeScript and this document as Markdown.
