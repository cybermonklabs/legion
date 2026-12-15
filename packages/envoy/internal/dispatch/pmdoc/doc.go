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
//   - SearchSnippet returns SearchCut: unchanged marked Markdown plus transient byte provenance
//     into the normalized SQL window. DisplaySearchSnippetJSON uses the statement's original
//     source and independent authored fields to return the same snippet tree and eligible
//     task-form-comment ordinals. PostgreSQL supplies the window's character start; the reader
//     aligns normalization's inserted spaces without reimplementing SQL casing or its regex.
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
// Reply quotes first match the document's position-separated text exactly, preserving existing
// matches and occurrence numbers. A visible-text quote can also omit a formula-token separator
// where it duplicates whitespace already held beside the formula. This second reading is built
// only after an exact miss; it changes no authored whitespace or quote matching outside replies.
//
// pmdoc imports no Postgres or HTTP package, and of ygo it imports only its crdt package, not
// its server.
//
// The Dispatch server uses pmdoc.
//
// # Inline math dollars
//
// Where the build reads math, each opening dollar tries the first dollar outside backslash
// pairs and balanced \text{…} groups on its line. Whitespace before that dollar or an ASCII
// digit after it fails the try; the opener stays text and a later dollar may open. Held groups
// keep their source unchanged. testdata/corpus/math-dollar-tries.md holds these readings in
// paragraphs, list items, quotes and table cells; math-canonical-source.json holds the shared
// Go and browser reading and writing rows.
//
// A held group must not cross a written formula boundary. A brace that would complete a formula's
// incomplete \text{ group is written \} in prose, an image's alt text, or a link's or an image's
// destination or title; both values and source stay unchanged. A completing brace in another
// formula, code, raw HTML, or text written as its own link cannot be escaped there. Both writers
// first keep it off the formula's line by writing a prose space as a soft line ending or by
// putting a line ending in code-span padding; both forms keep the reader's tree and formula bytes.
// The browser writes code values this scan reads with Go's line endings, never folding a line
// into a space. A boundary slot uses a free one- or two-backtick fence where available, so a
// longer fence does not turn a readable inline span into a code block. Both engines accept
// padding only where every written value line continues the paragraph, including the last
// line's padding space and closing fence. The browser caches each line verdict for the write.
// Math-grammar bare URL boundaries are checked against the following Markdown as written:
// the backslash escaping a text dollar must not let a URL absorb that text and a later formula.
// In an editor-only tree with no such line slot, a verb holding an apparent opener is split before
// its brace, preserving its literal content. Only a refused open text group uses \text {.
// Read and the position walk use that contextual source; Update preserves the live typed source.
// Real line endings and paragraphs end this context; other soft breaks stay spaces.
// Each table cell has its own context. The shared full-tree boundary rows in
// math-canonical-source.json hold both writers to two stable writes and reads.
// In the math writing grammar, every footnote label escapes its closing braces, in references
// and definitions alike. Base-grammar labels keep their previous spelling. Label keys and
// stand-in definitions use that same grammar so exchange and block reads resolve the same calls.
//
// # Line endings in Markdown
//
// Stored-text readers treat a lone carriage return as a line feed before tokenization or
// decoding. Each takes one byte, so source starts and outlines still index the original bytes.
// A CR LF is left unchanged by these readers. If the line-feed reading refuses stored text,
// they retry its original reading on the unspent budget, so previously accepted text stays
// readable. FindDecisionCard refuses nothing and always uses the line-feed reading. The
// display, VersionSource and write parses keep their LineFeeds normalization, including CR LF.
// Where a reader reads math, a carriage return in the body of a display formula is a byte of that
// formula, which every reader keeps: each of these readings leaves it as written, and reads the
// line endings around it, the formula's fences and its containers' prefixes among them, as line
// feeds (formula_line_feeds.go).
//
// Render writes a lone CR in ordinary text, a link or image title, or image alt text as &#13;.
// Readers decode that reference back to CR; they do not normalize decoded characters. In
// literals that do not decode references — code spans, code blocks and their fence info,
// front matter and raw HTML — Render writes LF instead. It prepares those literal values in
// its shared-input tree walk before computing code fences, container prefixes and offsets.
// Trees without a value to rewrite remain shared, and the caller's tree is never changed.
// A display formula's body is no such literal: Render writes each carriage return it holds as it
// is.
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
// # Regenerating fixtures
//
// testdata/corpus/ is the one markdown table of this repository: this package's
// tests read it through testdata/fixtures.json, Dispatch's web unit tests and
// the browser row of each markdown parity family whose shapes the corpus holds
// (seven of the eight) read the same file through
// packages/dispatch/web/src/__tests__/pmdoc-fixtures.ts, and none of the three
// keeps a copy of a shape but for four, each of which the table cannot hold:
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
//   - testdata/task-form-near/ keeps near misses outside the corpus: a near miss
//     that Go refuses cannot be a corpus document, and inline-escaped-box and
//     inline-two-spaces wait for a later fix of the live writer.
//     task-form-typed-plan_role holds a plan_role block, a type the live editor
//     cannot create yet, so its setMarkdown refuses the document;
//     plan-role-outside-task holds the same block outside a task, the control
//     that the refusal is the type's and not the task form's.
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
// For each fixture of the task form - each corpus file whose name opens with
// task- and each file of testdata/task-form-near/ - gen.ts also records
// testdata/task-form-live.json beside pm_json.
// The header of gen/task-form-live.ts states the live policies and raw-capture tie.
//
// testdata/task-form-live-main.json keeps the raw pinned-main captures
// unchanged, each beside the SHA-256 of the text it read. gen.ts refuses a
// capture once its text no longer matches. After adding or changing a task
// fixture, read it from a checkout of that commit with its own dependencies
// installed, then regenerate:
//
//	bun run gen/capture-main-live.ts --main <checkout>   # from pmdoc
//
// testdata/task-form-paste.json records what each step of the live editor's
// plain-text paste - withHardBreaks, the DOM round trip, then Slice.maxOpen
// and replaceSelection - changes in each live tree, written with
// packages/proof-editor/tests/live-paste.ts. A block id the paste's parse does
// not carry is the editor's own once the paste is placed, so the record leaves
// its arrival out. packages/proof-editor/tests/task-form-paste.test.ts holds
// the live editor to both files.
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
