# staging-reader-bundle.sh

Rebuilds a staging reader's Bun bundle from a reviewed source commit and checks it against a pinned SHA-256, so the read-only staging Job runs only a bundle that commit produces.
Run it in a trusted build checkout, never in the staging Job and never on a hosted runner.

```sh
bash scripts/e2e/staging-reader-bundle.sh COMMIT BUN_REVISION ENTRYPOINT SHA256 [NEW_OUTPUT]
# → the bundle's SHA-256 on stdout, exit 0
```

It refuses to start unless the checkout root is at `COMMIT` and pristine, `COMMIT`'s attributes set no `export-ignore` or `export-subst` (so `git archive` gives the exact tree), and `bun --revision` is `BUN_REVISION`.
It extracts `COMMIT` with `git archive` into a private directory, installs its frozen dependencies (`--frozen-lockfile --ignore-scripts`), and builds `ENTRYPOINT` (a committed regular `.ts` file) into one ESM bundle with every package bundled and no source map.
The bundle's metafile must name that one entrypoint and import no external module but the file and path built-ins.
The rebuilt bundle's SHA-256 must equal `SHA256`; with `NEW_OUTPUT`, a file that must not exist yet, it copies the verified bundle there.

**The digest pin is the guard.**
The import check reads only the metafile's imports, so a bundle that calls a runtime global, such as `fetch` or `Bun.spawn`, passes it; only the reviewed source and the pinned SHA-256 of what it builds say what the reader does.
Review the reader's source for those calls before pinning its digest.

Run `bun test scripts/e2e/staging-reader-bundle.test.ts` for its controls.
No fixture covers a wrong `BUN_REVISION`; the script refuses one before it builds.
