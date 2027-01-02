**Outcome:** A document upload or edit that opens more than 100 inline marks at one place is refused. A comment, a message and a read for display show such a text as it is written, and keep every block and the formatting of all other texts.

**Why:** Dispatch's reader of Markdown has a limit of 100 for nested constructs, but an opened `<span data-proof="…">` did not count towards it, so a text could hold more marks at one place than the limit allows (INFRA-8402).

**Change:**

- An upload, a replacement, a block edit, an inline edit and a table row with more than 100 marks open at one place answer the nesting error that they answer today for other constructs.
- Comments, messages and other fields refuse no text for its marks. A paragraph, a heading or a table cell above the limit is read as the text it is written with, and each other block as before. The split into blocks, the check of decision blocks, a reply's quote, the references of a block and the display read the same tree.
- An image and its description count as no mark, and neither does a link that holds only an image. A link that holds an image and a word counts as one.
- A document stored before is read for an edit and for a version with all its marks, as before.
- A reading encodes the attributes of each open mark once and keeps them with the mark. Each text has its marks in order when it is made, so the pass that sorted the whole tree again is gone. The order stays the same, and five rows of the counted render record the smaller counts.

**Proven by:** The tests, their controls and the Bazel targets under Verification, at the head named there.

**Not proven:** How many stored documents hold a text above the limit: they have not been counted. The editor's own reader has no matching limit here; that is separate work, and the two must agree before the editor's code answers in the place of this reader.

`DisplayTreeVersion` goes from 12 to 14. #22379 (INFRA-10563) makes it 13 and is expected to land first. With 14 here, Git reports a conflict between the two, where two 13s would merge in silence and leave the display trees stored by the first as they are. After #22379 lands, one merge of `main` resolves it, with the hash of the joined reading in the golden file.

## Verification

Each run is a Job of the remote test runner (`$LEGION_REMOTE_TEST`) on the build cluster.

|Run|Head|What ran|Result|
|---|---|---|---|
|`20270102T131804Z-6f2536f2d55d-6052`|`6f2536f2`|`go vet`, `gofmt`, the tests of the change, five controls, the reviewer's probes, the whole packages|one test failed by its own helper, which `a4d23c34` repairs, and the whole packages reached the 10-minute limit of plain `go test`, so the Bazel targets below judge them; each control fails; the probes find no difference in the order of marks in 40,000 texts and no new refusal|
|`20270102T131913Z-6f2536f2d55d-cf77`|`6f2536f2`|18 Bazel targets: `pmdoc`, `itemblocks`, `api/core`, `texttrees`, `texttreefill`, `storetest`, the dead-code checks, `//:gazelle_test`, `//:changelog_fragments_test`, the guides' line breaks|17 pass; `pmdoc_test_shard_1` failed by the same test alone|
|20270102T133730Z-a4d23c34515f-ea02|`a4d23c34`|23 Bazel targets: all eight of `pmdoc`, `conversations_test` and `graph_test` with their parts, the other small ones of `documents` and `graph`|@@AR@@|
|20270102T133730Z-a4d23c34515f-87dd|`a4d23c34`|the three parts of `documents_test` and `edit_time_test`, in a Job of their own|4 of 4 pass|

`a4d23c34` differs from `6f2536f2` in one line of one test helper.

The controls, each of which breaks one rule and must turn tests red:

- a field refuses a text above the limit, as it did before;
- a display reads every mark;
- the pass over the whole tree sorts the marks again;
- the attributes of a mark are not kept after they are encoded;
- a text keeps its marks in the order in which they open.

Checks: `dispatch results --issue INFRA-8402` at `a4d23c34515f43f2eb1ac83ef618c10d2d9a4918`.

## Contract change census

No request or response changes its form, and no refusal gets a new code. What changes for a client is which texts the nesting refusal answers.

Readers of text that a client sends, by `git grep -nE '\b(ParseWithSourceStarts|ParseInline|parseTableRows|ParseField|ParseFieldRendering|DefinedFootnoteLabels|ReadForDisplay|ReadTaskFormComments|renderedMarkdownQuote)\(|writtenReader|fieldReader' -- packages/envoy ':!*_test.go'`:

|Reader|What it reads|A text above the limit|
|---|---|---|
|`writtenReader`|uploads, replacements, block fragments|refused|
|`ParseInline`|the text of an inline edit|refused|
|`parseTableRows`|an inserted or replaced table row|refused|
|`ParseWithSourceStarts` (`itemblocks/split.go`)|the blocks of a comment or message|read as it is written; the other blocks stay|
|`ParseField` (`itemblocks/bounds.go`)|the check that a decision block is read as it was sent|the same|
|`ParseField` (`reply_blocks.go`, `SetQuote`)|the text that a reply quotes from|the same, so a reply can quote its words as written|
|`ParseFieldRendering` (`reference_targets.go`)|the references of a block|the same; such a text holds no reference|
|`DefinedFootnoteLabels`|the footnotes that a text defines|the same; the labels beside it are found|
|`ReadForDisplay`|comments, messages, documents and versions for display|the same|
|`ReadTaskFormComments`|the comment that marks a task form|such a task holds no task form|
|`renderedMarkdownQuote` (`find.go`)|a quote that is looked for as Markdown|looked for as plain text|

Readers of text that is stored already, by `git grep -nE 'pmdoc\.(Parse|ParseRendering|ParseVersionRendering)\b|DocumentBlocksFor\(' -- packages/envoy ':!*_test.go'`: `docs`, `documentkit`, `issuekit`, `decisionread`, `block_footnotes.go`, `specform` and `versions` read a stored document or version, a rendering of one, or a text whose upload already passed the limit. `going/eval` and the seed commands read texts of their own. They are unchanged.

Rollout: the server alone.
