**Outcome:** Dispatch's block type `Node` and its rules stand in a package of their own, `internal/dispatch/doctree`, which imports neither Yjs nor the reader and writer of Markdown. Nothing that a user sees changes.

**Why:** INFRA-8402 takes the Go reader and writer of Markdown out of the server. The code that stays has to stand apart from it first.

**Change:**

- `doctree` holds the block type with its marks and attributes, the facts of the editor's schema, the guards for blocks of other releases, block ids, the token of a block, the JSON of a tree for display, and the limits as numbers.
- `pmdoc` keeps the names that its callers use, as aliases in `pmdoc/doctree_names.go`, so no caller outside changes. A variable that an install or a test writes has no alias: it stands in `doctree` alone, behind a function.
- `pmdoc/schema` is a package that holds the two JSON files of the schema as bytes. The files stay at their paths.
- Functions that read only strings are in `text`.
- A depguard list names every package that `doctree` may import, so an import of Yjs or of `pmdoc` is refused.

The commits, in the order in which they are easiest to read: three rules lose their types of Yjs and of the writer; the schema's files become a package; what reads the served schema asks one function; the move itself.

**Proven by:** The proof of an unchanged move, the tests and the Bazel targets under Verification, at the head named there.

**Not proven:** @@NOT@@

It stands on #22525 and merges after it.

## Verification

**The move changes no code.** A program reads both packages before and after the move and compares each declaration, its comment included:

@@PROVE@@

@@RUNS@@

**Control of the import list:** @@DEPGUARD@@

**Other open pull requests.** Git was asked to merge each open pull request that changes a file of the move, once onto `main` and once onto `main` with this move on it:

@@CARRY@@

Checks: `dispatch results --issue INFRA-8402` at `@@HEAD@@`.

## Contract change census

No request, response, refusal, stored form or exported name of `pmdoc` changes.

|Reader of a path that moved|What changes|
|---|---|
|`packages/contracts/scripts/gen-go.ts`, its `README.md` and `BUILD.bazel`|the generated `schema_generated.go` is written to `doctree`|
|`packages/pi-legion` (`BUILD.bazel`, `dispatch-blocks-glue.ts`)|the skill scenarios read `doctree` too, and their glue knows a `pmdoc` whose block type is an alias|
|`MODULE.bazel`, `.github/release-version-args.json`|the new directory is in the lists of the release build|
|`bazel/test-case-exceptions.tsv`|the 16 rows of moved tests are gone: in `doctree_test` the cap of 60 seconds holds for them|
|labels `pmdoc:schema/blocks.json`|`pmdoc/schema:blocks.json`, in `packages/dispatch`, `packages/pi-legion`, `cmd/dispatch` and `pmdoc/genviews`|

The readers are those of `git grep -n 'dispatch/pmdoc' -- . ':!*.go' ':!tools/moves'`.

Rollout: none.
