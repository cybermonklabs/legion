# SeedBlocks: the worker's design, before any code (pod round of 2026-12-20 15:27Z)

Contract (pmdoc, brief-seedblocks.md):

```go
func StoredSeeds(markdown string) (*Node, error) // return ParseRendering(markdown): readSource already counts spellParseWork; parse sets node.source (titleSourceRung, codeSourceRung)
func SeedBlocks(tree, stored *Node) int          // seeds tree's unchanged top-level blocks from stored; answers how many
func HoldsCandidate(doc *Node) bool             // return holdsCandidate(doc)
```

SeedBlocks:

- Hash: one 64-bit maphash per top-level block, as run_segments.go does: each node's type, text, mark types and child count, plus the core attributes Equal compares, through appendCoreEntries(scratch, typ, tokenAttrsOnly, false) (numbers normalised for NaN and ±0). Block and carried attributes add order-independently: strings by name and value, other values by name, nil values not at all, so two blocks Equal calls equal hash alike.
- Typed top-level blocks add their id to the hash; a pair with different ids is never seeded.
- Alignment: anchors are hashes that occur once in each document, kept only where Equal (and the typed id) holds, reduced to a longest increasing subsequence over the stored index. In each gap between anchors, the common prefix and suffix match by hash, then Equal, then typed id. A matched pair has source copied node by node. Returns the count of matched blocks.
- Cost: O(n log n) in blocks, linear in bytes. Work counted in spellScanWork: each block's hashed bytes, plus 2*min(size) per Equal check.

Tests planned (seed_blocks_test.go):

- one per row of TestEachWriterIsSpelledAgainAtTheRungItsMarkdownWrites, each with a trailing plain paragraph the tree changes;
- a block inserted before the unchanged one, and one deleted before it;
- two equal title paragraphs, one with references and one raw, with an edit in a third block, and the first copy deleted so the copies cross;
- a callout seeded under the same id and not under another id;
- a HoldsCandidate row;
- a cost row at 1,000 and 4,000 blocks, half repeated, run alone through alonetest (the work counters are process-wide).

BUILD.bazel: seed_blocks.go after search_origins.go; seed_blocks_test.go after search_origins_test.go.

The docs side is on legion/INFRA-7437-wip at 8cab3d28 (stored_seeds.go, settlement, livewrite, mutation, stored_seeds_test.go), untested.
