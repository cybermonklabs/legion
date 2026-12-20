# Brief: pmdoc seeds a room tree's unchanged blocks from the latest stored version (INFRA-7437)

## Goal

A room's tree (read from the live Y.Doc) carries no seeds: no node knows the rung its stored bytes wrote it at (`Node.source`, `sourceRungs` in `pmdoc/spell_ladder.go`; set by the markdown parse in `pmdoc/parse.go`, `titleSourceRung` and `codeSourceRung`, only where the node's bytes are exactly that rung's). So `Spell` spells a room tree from each node's first choice, and an edit in one block can change the stored bytes of another block the stored version spelled at a later rung (see `TestEachWriterIsSpelledAgainAtTheRungItsMarkdownWrites` in `pmdoc/spell_source_rung_test.go`: the same tree with no seeds writes another spelling).

Add to pmdoc what the docs package calls to seed a room tree from the latest stored version's markdown. The docs wiring (settlement, version capture, live writes) is NOT yours; another writer does it in `internal/dispatch/docs`. Your API is its contract:

```go
// StoredSeeds is the parse of a stored version's markdown as a room reads it (ParseRendering),
// each node carrying the rung its bytes wrote it at (its seed). The parse is counted as Spell's
// parse work (spellParseWork).
func StoredSeeds(markdown string) (*Node, error)

// SeedBlocks gives each top-level block of tree that stored holds unchanged the seeds of that
// stored block, node for node, and answers how many blocks it seeded.
func SeedBlocks(tree, stored *Node) int

// HoldsCandidate reports whether doc holds a node Spell searches (holdsCandidate).
func HoldsCandidate(doc *Node) bool
```

## Rules (the architect's, binding)

1. A top-level block of `tree` takes seeds only from a top-level block of `stored` that equals it node for node (`Equal`, which ignores block ids), and, for a typed top-level block (`typedBlock(type)`), whose block id is also equal. Stored markdown carries no block id for an untyped block, so a parse mints fresh ones: ids cannot be compared there.
2. Copy `source` from each stored node to the equal tree node, walking both blocks in parallel. Do not change anything else. A tree node that already carries a seed keeps the copied one (the blocks are equal, so the seeds come from bytes of the same content); do not special-case it.
3. Alignment in document order, so that an inserted or deleted block does not shift the matching of the blocks after it. Cost: linear or n log n in the number of blocks, never a quadratic LCS (documents hold thousands of blocks). Suggested: a 64-bit hash of each block's content (type, text, marks' types, children, attributes but block ids; a collision only costs an `Equal` check), anchors on hashes that occur exactly once in each sequence, kept in increasing order by a longest increasing subsequence over the stored index (n log n), then in each gap between anchors match the common prefix and common suffix by hash and `Equal`. Every candidate pair is checked with `Equal` (+ typed id) before seeding.
4. Count the alignment's work in pmdoc's work counters: the bytes of text each hash walks (`spellScanWork`) and each `Equal` check's nodes or bytes, so a cost row can show it.
5. Repeated equal blocks may align to each other's copy. That is safe because a seed is only a start: each seed already holds the exact-byte rule from the parse, and `Spell`'s block readings verify it, falling back to the first choice (`TestASeededNodeThatMisreadsIsReadAtItsFirstChoiceNext`).

## Tests (pmdoc, extend `spell_source_rung_test.go` or a new `seed_blocks_test.go`)

- For each row of `TestEachWriterIsSpelledAgainAtTheRungItsMarkdownWrites`: a stored document of that row's block plus a plain paragraph; the room tree is the stored parse with every seed cleared (as that test clears them) and the plain paragraph changed. Without `SeedBlocks`, `Spell` writes the row's `first` for the unchanged block; with it, the unchanged block's bytes are the row's `stored` bytes, and nothing is lost.
- A new block inserted before the unchanged block (and one deleted before it): the unchanged block is still seeded and keeps its stored bytes.
- Two equal paragraphs whose stored bytes differ by their context (for example one title written at its references and one raw, both faithful), and an edit in a third block: after `SeedBlocks` and `Spell` both read back, nothing is lost.
- A typed block whose id differs is not seeded.
- A cost row at two block counts (for example 1,000 and 4,000 top-level blocks, half of them repeated): `SeedBlocks`' counted work grows linearly (assert the ratio of counted work is within, say, 1.2 times the ratio of block counts), and every unchanged block is seeded.
- Planted control (run it, do not commit it): make `SeedBlocks` a no-op and show the first test row fails; record the command and output in your report.

Follow the repository's test rules in `docs/testing.md`: no test reads the wording of a prompt or source, deterministic, isolated. Existing helpers: `spelledLossless`, `spelledWith`, `requireReadsBack`, `manyCandidateTrees` in pmdoc tests.

## Workspace and limits

- Workspace: `/legion/workspaces/cybermonklabs/legion/infra-7437` (a jj workspace; do not run jj or git commands that change it; do not commit).
- Writable paths: `packages/envoy/internal/dispatch/pmdoc/seed_blocks.go` (new), `packages/envoy/internal/dispatch/pmdoc/seed_blocks_test.go` (new), and `packages/envoy/internal/dispatch/pmdoc/BUILD.bazel` (add the two files to the existing `go_library` srcs / `go_test` srcs lists in sorted order, as Gazelle would).
- Read first: `AGENTS.md` (root), `packages/envoy/AGENTS.md`, `packages/envoy/internal/dispatch/pmdoc/` files named above, `docs/testing.md`.
- The pod is shared: run every go command under the build lock, one at a time, `GOMAXPROCS=2`: `flock /legion/scratch/tmp/i7437/build.lock env GOMAXPROCS=2 go test ./internal/dispatch/pmdoc -count=1 -run '<your tests by name>'` from `packages/envoy`. Never run the whole pmdoc package (it takes 20 minutes); run your tests by name, plus `TestEachWriterIsSpelledAgainAtTheRungItsMarkdownWrites` and `TestASeededNodeThatMisreadsIsReadAtItsFirstChoiceNext`. Also `gofmt -l` your files and `go vet ./internal/dispatch/pmdoc/` under the lock.
- Comment rule, in the repository's words: a comment says why, and only where the code cannot show it; it never restates the code, narrates the change, records history or an incident, quotes a Dispatch issue or leaves a TODO.

## Report

The files changed, the exported API exactly as written, the alignment algorithm and its complexity, each test with its result, the planted control's command and output, and the cost row's numbers.
