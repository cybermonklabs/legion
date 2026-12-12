// Package pmdoc reads, renders, parses, diffs, and marks a Proof/Milkdown
// ProseMirror document stored as a Yjs XmlFragment, in pure Go.
//
// A Proof document lives in Postgres as a Yjs update stream. This package
// owns the tree shape that stream decodes to — a plain Node model restricted
// to Proof's Milkdown schema (commonmark + GFM + frontmatter + code_block,
// plus Proof's marks: proofSuggestion, proofComment, proofFlagged,
// proofApproved, proofAuthored, dispatchAsk) — and its document operations:
//
//   - Read decodes a *crdt.YXmlFragment (via github.com/reearth/ygo) into a *Node.
//   - Render turns a *Node into canonical markdown.
//   - Parse turns markdown (via goldmark) back into a *Node.
//   - Update writes the minimal Yjs change that turns a fragment's current tree
//     into a target *Node, porting y-prosemirror's updateYFragment diff so a
//     one-word edit produces a one-word delta instead of a full-document replace.
//   - FindQuote, FindMark, MarkRange, Unmark, and Splice locate and edit ranges
//     within a tree by quoted text or existing marks.
//   - RenderExchange and ParseExchange write and read the exchange form a caller asks for
//     explicitly (ExchangeFormat): each block in an envelope of its own carrying its id, its
//     typed attributes in the JSON form Node.JSON writes them in, and its base revision.
//     Canonical Markdown carries a typed block's id and its Markdown attributes, and no other
//     block's id; the exchange carries every block's, and a paragraph's or a heading's text as
//     the canonical inline projection that Markdown writes.
//
// Core node and mark attributes have typed fields. Each field distinguishes a
// missing value from an explicit null so a document can be sent back as read.
// Unrecognized values from Yjs are retained for re-encoding. A typed block's
// values follow the installed manifest instead of the fixed core schema.
// Go callers read and write ask and check values through AskView and CheckView,
// generated from schema/blocks.json. Regenerate them with
// go generate ./internal/dispatch/pmdoc/ from packages/envoy.
//
// The three record marks a suggestion, comment or ask anchors to
// (proofSuggestion, proofComment, dispatchAsk) do not exclude their own type,
// so two of one type may cover one character: each is stored under its own
// Y.Text attribute key (markAttributeKey) and found by its type and id.
//
// pmdoc imports no Postgres or HTTP package, and of ygo it imports only its crdt package, not
// its server.
//
// The Dispatch server uses pmdoc.
//
// # Line endings in Markdown
//
// Stored-text readers treat a lone carriage return as a line feed before tokenization or
// decoding. Each takes one byte, so source starts and outlines still index the original bytes.
// A CR LF is left unchanged by these readers. If the line-feed reading refuses stored text,
// they retry its original reading on the unspent budget, so previously accepted text stays
// readable. FindDecisionCard refuses nothing and always uses the line-feed reading. The
// display, VersionSource and write parses keep their LineFeeds normalization, including CR LF.
//
// Render writes a lone CR in ordinary text, a link or image title, or image alt text as &#13;.
// Readers decode that reference back to CR; they do not normalize decoded characters. In
// literals that do not decode references — code spans, code blocks and their fence info,
// front matter and raw HTML — Render writes LF instead. It prepares those literal values in
// its shared-input tree walk before computing code fences, container prefixes and offsets.
// Trees without a value to rewrite remain shared, and the caller's tree is never changed.
//
// # Equivalence with the browser
//
// Proof's real editor is a Milkdown/ProseMirror instance running in the
// browser, collaborating over the same Yjs document this package reads and
// writes. pmdoc is only correct if a tree it reads, writes, or edits decodes
// identically to what that browser editor would produce or accept — "identical"
// meaning the same ProseMirror JSON, not byte-identical Yjs updates (Yjs does
// not fix map-attribute key order, and CRDT structure sharing means two
// updates can encode the same tree differently).
//
// The package is tested against that property directly, not against a
// reimplementation of the schema: every fixture's expected shape is produced
// by the headless Milkdown engine (@legion/proof-editor/headless),
// and every Update result is decoded back with the browser's own
// y-prosemirror, not with this package's Read. See read_test.go,
// update_test.go, engine_answers_test.go and gen/engine.ts.
//
// At a text edge, U+000B and U+0085 are written literally: their references decode as U+FFFD.
// Their classes can prevent a delimiter run from opening or closing, and the browser editor's
// engine takes U+0085 for a letter where goldmark takes it for whitespace. Such a textblock is
// also read back under the engine's character classes (engineMarkdown). The writer keeps the
// first writing both readers read back as the tree; else the first that Parse reads back and the
// engine reads less only marks whose delimiter run stands right beside either character, with
// their delimiters as text: the readers' one exception for such text. It searches link-boundary
// placements that keep each mark, crossing marks included, and writes a strong or emphasis mark
// whose run of `*` the engine cannot open or close beside U+0085 as the same mark held with `_`
// inside one held with `*`, and such a strikethrough with one `~`. Only where no writing of a tree
// that keeps a mark reads back either way is that edge mark removed. Textblocks without either
// character at a text's edge keep their existing search.
//
// # Regenerating fixtures
//
// testdata/corpus/ is the one markdown table of this repository: this package's
// tests read it through testdata/fixtures.json, Dispatch's web unit tests and
// the browser row of each markdown parity family whose shapes the corpus holds
// (seven of the eight) read the same file through
// packages/dispatch/web/src/__tests__/pmdoc-fixtures.ts, and none of the three
// keeps a copy of a shape but for six, each of which the table cannot hold:
//
//   - writer_spelling_test.go spells its rows itself - corpus blocks among
//     them, and the bodies two deleted browser rows wrote - because what
//     it asserts is the bytes Go stores for a shape, which the table does not
//     carry: fixtures.json's rendered_by_milkdown is the browser engine's
//     re-serialization of its own parse (a backslash escape) where Go stores a
//     character reference, and render_test.go's
//     TestRenderMatchesMilkdownForFixtures compares the two only through plain(),
//     which strips both.
//   - packages/dispatch/e2e/unknown-directive.stub.e2e.ts keeps bodies of its own,
//     because each carries a container the block schema does not know, and the
//     generator's writing parse refuses such a document outright, as the document
//     service does. A Conversation body is drawn by the read-only engine instead,
//     so no corpus file can hold them.
//   - packages/dispatch/e2e/header-only-table.e2e.ts keeps two tables with a
//     short body row, as packages/proof-editor/tests/live-headless-parity.test.ts
//     does without a browser, because Go's parse pads a short row and the browser
//     engine reads it as written, while TestParseMatchesMilkdownForFixtures and
//     TestRenderParseRoundTrip hold every corpus file to the engine's parse. A
//     priority's description, which the editor loads with setMarkdown, holds
//     them as written.
//   - packages/proof-editor/tests/fixtures/inline-unicode-boundaries.json keeps
//     192 seeds, which this package's TestRenderInlineUnicodeBoundaryFixtures,
//     packages/proof-editor/tests/inline-unicode-boundaries.test.ts and the
//     browser rows of packages/dispatch/e2e/inline-writer-boundaries.e2e.ts
//     read, because each member's input is a tree that no parse of its text as
//     written gives - its mark holds whitespace at an edge, which a parse never
//     puts under a mark from whitespace written as it is - and its seed is that
//     tree's spelling as references: the tree comes first and the seed from it,
//     where a corpus file's tree is the engine's parse of its markdown.
//   - packages/proof-editor/tests/fixtures/inline-writer-trees.json keeps five
//     sets of paragraphs, each as the tree the editor holds, run by run, with
//     the reading both readers must give back: this package's
//     TestRenderWritesNoReplacementReference reads `replaced`, and
//     packages/proof-editor/tests/inline-unicode-boundaries.test.ts and the
//     browser rows of packages/dispatch/e2e/inline-writer-boundaries.e2e.ts
//     read all five. No parse gives such a tree, where a corpus file's tree is
//     the engine's parse of its markdown: `replaced` holds a control character
//     or a noncharacter inside or right beside a strong, emphasis or
//     strikethrough run, and no Markdown spelling of such a run reads as its
//     tree in both readers - and two trees a parse does give, a symbol outside
//     the Basic Multilingual Plane alone between two strong runs, which the set
//     holds because the check that no writer writes a reference both readers
//     decode as U+FFFD reads this set and no corpus entry; `literal` holds
//     inline code holding `&#xD834;&#xDD1E;`, the references to both halves of
//     a surrogate pair, with no mark, beside strong or emphasis runs or inside
//     a strong, trees a parse does give, which the set holds because the
//     browser writers' rows of characters that decode as U+FFFD read it beside
//     `replaced` and hold each writer to writing that text as it is; `touching`
//     holds marks held with `_`, which no parse gives, since a parse holds
//     every mark with `*`; `astral` holds paragraphs as a paste leaves them, a
//     space under strong among them; and
//     `unicode` holds a strong over a tab and `Mid` with an emphasis over `Mid`
//     alone, the tree each writer starts from, built as the editor's document
//     because a person's edit leaves it so (a paste turns a tab into a space).
//   - packages/proof-editor/tests/fixtures/inline-touching-edges.json keeps 1,863
//     paragraphs - touching and nested strong, emphasis and strikethrough
//     marks, marks whose only text is a delimiter character, marks that
//     differ only in the marker they hold, chains of three and four touching
//     marks, a literal backslash at a junction or right before a run, a symbol
//     outside the Basic Multilingual Plane alone between two runs, a mark
//     nested at a junction, a byte-order mark at a junction, five touching
//     marks whose first strong closes before U+0085, one-character words
//     whose other run stands beside U+0085, and literal `$x$` under strong
//     touching emphasis held with `_` - each as the tree the
//     editor holds, with the reading both readers must give back from the
//     browser writers' Markdown, which this package's
//     TestRenderTouchingEdges, the row
//     `touching and nested marks keep their marks at any junction` of
//     packages/proof-editor/tests/inline-unicode-boundaries.test.ts and the
//     browser row of that name in
//     packages/dispatch/e2e/inline-writer-boundaries.e2e.ts read; Go's writer,
//     which keeps a space at a mark's edge inside the mark, is held to the
//     tree's own reading. `readsBack`, where present, instead holds every
//     writer to the declared reading less marks whose delimiter run stands
//     right beside U+000B or U+0085. The corpus cannot hold them: many hold
//     marks held with `_`, which no parse gives, since a parse holds every
//     mark with `*`, and the set's point is the tree a person's editing leaves,
//     from which each writer starts, where a corpus file's tree is the
//     engine's parse of its markdown.
//
// testdata/fixtures.json and testdata/splices.json are generated, not
// hand-written. To add a document fixture, drop a markdown file in
// testdata/corpus/ and regenerate:
//
//	bash gen/engine-answers.sh   # record engine questions and rewrite fixtures through gen.ts
//	cd gen && bun run check     # verify they are up to date (CI)
//
// gen is a workspace member, so the repo-root bun install covers its
// dependencies, @legion/proof-editor among them.
//
// gen/gen.ts parses corpus files with the headless engine, encodes their
// ProseMirror docs as Yjs updates with y-prosemirror, and records markdown,
// pm_json, base64 updates and the reading a reader sees of the document
// (@legion/proof-editor/reading, the paragraphs and tables of the DOM the
// schema draws) side by side. It also runs ProseMirror's replaceRange for its
// documented splice cases and writes their engine JSON.
// Go tests decode Yjs updates with Read, compare browser fixture JSON, and
// compare Splice with those replaceRange results; Update output is decoded
// by the browser's y-prosemirror.
//
// No Go test runs the engine. testdata/engine-answers.json holds the engine's
// answer to each question the tests ask it (a markdown's reading, the reading of
// a markdown a test names (named-markdown), which a test of packages/proof-editor
// finds by that name, an Update result's y-prosemirror decoding, the browser edit
// of one document, the entity names the engine decodes, the markdown the live
// Proof editor writes for a document's JSON (serialize) and the markdown its
// headless engine writes for one (serialize-headless)), each beside its input,
// and gen.ts writes and checks it with the other fixtures. A test whose question
// the file does not answer fails; record and answer the questions again with
//
//	bash gen/engine-answers.sh   # needs go and bun
package pmdoc

//go:generate sh -c "cd ../../.. && go run ./internal/dispatch/pmdoc/genviews"
