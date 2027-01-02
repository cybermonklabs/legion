# Proof editor architecture

`@legion/proof-editor` is Dispatch's document editor, on Milkdown, ProseMirror and Yjs.
The Dispatch web app draws and edits documents with it, and the server's Go document parser is tested against how it reads them.
Part of `src/` is copied, from the `sjawhar/proof-sdk` fork and from micromark; the rest is legion's own.
`AGENTS.md` says how to work in it.

## Entries

`package.json`'s `exports` splits the package so that a host loads only what a view needs:

- The editor (`.`): editing, with marks, typed blocks and collaboration.

- The display view (`./display`): draws a shown document with no editor and no collaboration library.

- The live transport (`./transport`): the Yjs document, the Hocuspocus connection and the unsent edits, a chunk that loads with the first document that connects.

- The editing session (`./editing-session`), with no library: it holds a document's connection, the editor view over it and the input no store holds, so a host imports it with its first screen.

- The unload fallback (`./unload-fallback`), with no library: what a page keeps in `localStorage` as it is left, and the move of it into the store at the next load, which a host registers and runs with its first screen.

- The store of unsent edits alone (`./pending-store`), with no Yjs, which the web app's Inbox line reads.

- The promises over IndexedDB's requests and transactions (`./indexed-db`), which the store of unsent edits and the web app's kept upload files share.

- The headless engine (`./headless`): parse and serialize with no DOM, for the web app's Markdown rendering and the Go parser's fixture generator.
  It builds a prosemirror-model schema from plain specs and parses and writes through `@milkdown/transformer`, and loads neither `@milkdown/core`, `@milkdown/utils` nor a Milkdown preset, so a page that draws Markdown takes no prosemirror-view.

- The engine's file (`src/engine-bundle.ts`): the headless engine as one script for a bare JavaScript engine inside another process, such as V8 in a Go server.
  It needs no global of a browser or of Node, and Dispatch's server runs it (`packages/envoy/internal/dispatch/editorengine`).
  It sets the global `dispatchEngine`, whose `install` takes the block schema, whose `ready` says when the engine is built, and whose `call` takes one request and gives its answer, both as JSON.
  The operations come from the modules that it lists in `MODULES`: `src/engine-host.ts` reads, writes and changes blocks, and `src/server-text-ops.ts` gives the server's reader and writer.

- The server's reader and writer (`src/server-text.ts`): `createServerText` builds one headless engine with the writing settings of the server (`src/server-writing.ts`) and answers in the engine's nodes.
  `writeRuns` writes blocks that stand one after the other, says at which byte each block stands, and reads its own text back to say whether that gives the same blocks (`src/read-back.ts`).
  Its writer leaves out a backslash in a word, and angle brackets around an address, that the text reads the same without (`src/bare-words.ts`), and writes a rule as `---`, because stored texts are spelled so.
  It first writes the whole run in its barest spelling, and the one reading back decides: a second writing, which reads each paragraph and heading in its place, follows only where the blocks read otherwise.
  Text that gives back the very bytes that it was read from is not read again.
  A paragraph, a heading or a table cell that has 4 KiB or more with every backslash keeps them all (`EVERY_ESCAPE_BYTES`), so a part of it reads alone as it reads in the whole.
  All this stands in the server's settings alone, so the shared writer's settings stay as the page has them.
  `readPieces` reads a text or a piece of one, says at which byte each block stands, and counts what the server's limits count (`src/markdown-counts.ts`).
  It refuses each text that the server's Go code refuses (`src/server-refusals.ts`), because what Dispatch takes must not depend on which code reads it.
  A rule that the block schema states stays in Go: there the answer names the typed block and its attributes as written.
  `src/engine-host.ts` takes the same writing settings and the same reading of a part (`src/part-reading.ts`).

- The places in a text (`src/text-places.ts`): where code, links and questions stand in the Markdown of a comment, a question or a message, in bytes of the text as given.
  It reads the syntax tree before any block is made, so it answers for a text that the editor refuses.

- The server's reader for texts that are only shown (`src/server-display.ts`): `displayTrees` gives every text a tree, also one that the strict reader refuses.
  A block that nobody can draw stands there as its lines, and the blocks beside it are drawn.
  The mode of a text says whether it is a document's newest text, an older version, a comment or an agent's answer.
  `displayOutlines` (`src/server-outline.ts`) says where code, links, marks, comments and blocks stand in the same text, from the parse that the tree is made of.
  The rows in `packages/envoy/internal/dispatch/doctext/testdata/display` hold both to the server's Go reader, and a row on which the two differ says why.

- The undo history of a native text box (`./textarea-history`), which the web app's textareas keep in place of the browser's: prosemirror-history over a state that mirrors the box's text, and the key rule by which both a box and the editor read Undo and Redo.
  It loads neither prosemirror-view nor Milkdown nor Yjs, which `.` loads, so a textarea takes it with no editor and no collaboration library.

- Smaller entries, each for one need: `./roots` loads no library, `./testing` serves a host's tests, and `./sync-wire` is JavaScript, since the browser suite's Node strips no types under `node_modules`.

## Invariants

- Edit a copied file only as little as the change needs; put new behaviour in a module of legion's own that the copy imports.

- The live editor and the headless engine take their remark plugins from one list (`src/remark-plugins.ts`), so a body reads alike wherever it is parsed.

- The live editor and the headless engine take their Markdown writer's settings from one object (`markdownWriterSettings`, `src/markdown-writer.ts`), so a document is written alike wherever it is written, and neither names a handler of its own.
  A paragraph, a heading or a table cell is written in two spellings: the plain one, which leaves text that ends in a space before a mark as it is, and the one with every escape.
  The plain one goes out where the engines read both alike, or where it alone reads back as what the block holds, because stored texts hold it and the server's own spelling is nearer to it.
  The escaped one goes out everywhere else, also where neither reads back whole and where the reading fails, since it loses less.
  The two are read in their place alone (`src/trial-reading.ts`), a list item, a table cell and the footnotes they name, since a write reads no more of the document than that.
  The root handler notes those footnotes first and holds the characters beside marks (`holdCodedNeighbours`), so a root handler of another's own goes in through `preparedRoot`, and without it the writer throws.

- The characters beside the delimiters of bold, italic and struck words are classified whole, in the reader and in the writer (`src/whole-characters.ts`), as the server does: micromark looks at one UTF-16 unit and takes half an emoji for a letter.
  The reader and the writer change together, because the writer codes the letter that would keep a mark from opening or closing.
  A character that the writer codes is coded whole, never one of its two units, and only where the reference reads as that character (`src/coded-neighbours.ts`): a control character beside a mark can cost the mark, and never the character.

- In a quote, the parser counts the blank lines below a list as lines of that list, so they decide how far apart its items stand.
  Which list or item they count for, and how many it takes, depends on what follows and on the footnotes and typed blocks around the list (`src/quoted-list-spacing.ts`).
  The writer writes as many as the spacing needs, also where the list ends its quote, and none that would spread a tight list.
  A blank line that counts for such a list says nothing about the item around it, so an item shows its spacing between two other blocks or below itself.
  Where the library's own blank lines read back right, they stay, so that such a text keeps its bytes.
  Its join stands last in `join`, because the library asks the last join first.

- The editor and the headless engine share one spec object for each node and mark of Dispatch's own (`src/editor/schema/`, `src/block-schema.ts`, `src/dispatch-marks.ts`, `src/empty-list-paragraph.ts`, `src/covered-cells.ts`); the editor wraps them in `src/milkdown-plugins.ts`.
  The headless engine's copies of the Milkdown preset specs (`src/editor/schema/headless-schemas.ts`) must equal the presets, which `tests/headless-schemas.test.ts` checks.

- A reader matches the references of a footnote with its definition by the characters that spell the name in the Markdown, before it decodes them.
  So the writer spells one name in one way wherever it stands (`src/footnote-writer.ts`).

- A footnote that is the only block of a list item, and whose text starts on the line below its name, makes that item spaced when it is read.
  The writer starts the text there only for a spaced item that the reader would else take as one without space (`noteFootnotesThatSpaceItems` in `src/footnote-writer.ts`).

- A Markdown table has no cell over several columns or rows.
  The writer puts an empty cell in each place that such a cell covers, so each cell after it stays under its own heading (`src/covered-cells.ts`).
  It counts at most 1,000 columns for one cell and 100,000 covered cells for one document, as the Go writer does (`maxColspan` and `maxSpanCells` in `packages/envoy/internal/dispatch/pmdoc/render_table.go`).
  The tables of one document grow by at most 10,000 cells in all, because a longer text holds the page for seconds.
  A table past one of these limits is written without the empty cells.

- The Go parser's fixtures (`packages/envoy/internal/dispatch/pmdoc/gen`) are made with the headless engine so the server reads a document as the browser does.
  The two parsers enforce the same block nesting bound, so `maxBlockNesting` (`src/block-nesting.ts`) and `maxNesting` (`packages/envoy/internal/dispatch/pmdoc/nesting.go`) change together.

- The editor and the Go parser follow one rule for the ends of lines (`src/line-feeds.ts`), for the link definitions that stay as text because nothing uses them, and for the spacing of a list item that holds a definition (both in `src/link-definitions.ts`).
  The server reads what the editor wrote and the editor reads what the server stored, so a change to one of these rules changes both sides.
- The engine's file makes no block id.
  A typed block's Markdown holds its id, so a typed block that brings none takes the next of the request's `ids`, and a call whose list is too short fails.
  Every other block without an id comes back without one.

- A position that the server's reader and writer answer counts the bytes of UTF-8 (`src/utf8-offsets.ts`), because Go counts bytes and JavaScript does not.
  The writer takes each position while it writes (`src/written-blocks.ts`), so it holds where the text reads back otherwise too.

- A change inside a long block costs what its piece costs, and gives what the whole block gives.
  `src/engine-piece.ts` cuts one piece for each change that stands apart from the others, at spaces that the block's stored Markdown shows as they are, and the engine reads the written pieces back.
  Where it finds no such space, or a piece reads otherwise, it takes the whole block.
  `tests/engine-piece.test.ts` holds the two against each other.

- Words of a long paragraph can be read and written without the rest of it (`src/stretch.ts`).
  The caller cuts them out at blanks, and says which signs and marks stand in the rest of the paragraph.
  They stand alone only where their stored text reads as their stored nodes and no sign in them can pair with one outside them, so what is read and written is what the whole paragraph gives.
  Where that is not sure there is no answer, and the caller hands over the block: a doubt costs time, and never another text.
  `src/upload-stretches.ts` is the operation for words that are sent, and `tests/stretch.test.ts` holds it against the whole block.

- The block-id plugin and the Go document service keep a duplicated block id by one rule, which the shared corpus (`packages/envoy/internal/dispatch/pmdoc/testdata/block-id-corpus.json`) holds: `tests/block-id-corpus.test.ts` runs each of its browser forms as real editor transactions, and Go's docs package runs its Go forms, each side making the change with its own edits and reading the same answer.
  A change to the rule changes the corpus and both runners in one change.

- The editor's controls (the Insert and Edit table buttons and their menu, the link address box, the selection bar's buttons and the outline handle) and the frame of the line that says how to leave the text come from `@legion/design/dom`, which loads no React.
  A host that draws the editor imports `@legion/design/theme.css` into its Tailwind stylesheet, since those controls have no look without it.
  This package keeps their focus, keys, names, roles, position, layer and touch spacing.

- `src/lib.css` and `src/outliner.css` take their text sizes, spaces, corners, colours and layers from the scale and the roles of `@legion/design`, so a host of the editor loads its theme (`@legion/design/theme.css`).
  The menus, the link address box, the selection bar, the outline handle and the line that shows where a dragged block goes stand on the layer of the package's popups (`--layer-popup`); the gutter buttons have no layer of their own.
  `src/lib.css` omits the fork's rules that no element of this editor has (`.attestation-*`, `.mark-selection-bar*`, the variables of the provenance colours and gutter, and `--content-max-width`).
  It omits what the host draws: the default colours and font (the host gives `--bg-color`, `--text-color`, `--font-family` and the colours of code and quotes), the sizes of `h1` to `h3`, the size of code in a line, the colour of links, and the looks of inserted, deleted and replaced words (`span[data-proof="suggestion"]`, `.mark-replace-insert`) and of the words a comment is being written on (`.mark-compose-anchor`).
  It holds the rules of `h1` to `h3`, equal without their sizes, as one, sizes the code in a block, writes the line that opens a diagram's source in ordinary letters, and draws no line over that source.
  It keeps the fork's text of 16 px on a line of 1.6 with bold headings: a document's text is content, and content keeps its sizes when the controls around it move to the scale.
  It also keeps the indent of a list (`1.5em`), since the numbers in it grow with the text, and the full round of the selection bar, since the theme has no variable for it.
  In a slot (`.not-prose`), where the host draws parts of its own in smaller text, it keeps the fork's space under paragraphs, lists, their items, headings and code blocks, its space around a rule and its size of code, all measured from that text; the head and the foot of a decision's card are slots too, but there Dispatch's `styles.css` takes the editor's rules back.

- In a text that takes keys, Tab is typing: it moves a list item (`src/list-tab.ts`) or goes from cell to cell, and where it can do neither the editor keeps it and a line names the way out (`src/tab-stays.ts`), because the next keys would act on the host's page.
  Control+M and then Tab leaves every text alike (`src/list-tab-exit.ts`), so a person with a keyboard alone gets out.
  The plugin stands behind the others that take Tab, the reference picker's and the list's, but before the table preset's own Tab keys, since Milkdown puts its key bindings behind every plugin, so it goes from cell to cell itself.

- A plugin keeps nothing that a person waits on in its ProseMirror view, such as an armed key or a line on the page: an open editor gets further plugins, as that of the others' cursors a frame after its text, and each time ProseMirror destroys the view of every plugin and makes it anew.

- An image keeps the link around it as two attributes of its own, `link` and `linkTitle` (`src/editor/schema/linked-image.ts`), because the editor drops every mark on an image.
  The server's parser holds the same two, so a change to one side changes both.
  Where the page's manifest may not create the link yet (`createsImageLinks`), `installCreationGate` (`src/lib.ts`) makes a paste and a suggestion's accept read the picture without it (`withoutImageLinks`, `withoutImageLinkRules`); `setMarkdown`, the collab sync and the headless engine still read it, so a stored link stays.

- The typed-block grammar's types come from `@legion/contracts`, whose `schemas/block-schema.schema.json` the server shares; the editor declares none of its own.

- A module that acts when it loads joins `sideEffects` in `package.json`: a bundler drops every other module a page does not reach.

- The web app reaches the editor stack only through this package's `exports`, writes no class into the editor's DOM, and brings each editor gap here (`packages/dispatch/ARCHITECTURE.md`).

- A paste or a drop keeps a record's mark only where no other text of the document carries it, and only where it moves or replaces text under that mark or brings it from this editor's own last copy or cut (`src/record-mark-copies.ts`).
  A paste of plain text whose Markdown writes the mark itself keeps it too, where no other text carries it.
  The first paste of this editor's own last cut keeps it also directly beside text that carries it, since the two are then one place, but only while the text under the mark is exactly what the cut left: where the cut words are back, the paste is a second copy.
  A pasted cell keeps it also where the record marked the same words in the cell that it replaces; otherwise one repetition of the pasted cells keeps it.

- A copy's plain text holds the spaces at the two ends of the selection as spaces, and none at the other line ends, because the writer stores a space there as `&#x20;` and a person would read that code (`src/record-mark-copies.ts`).

## Decisions

- `src/` imports the fork as `proof-sdk-upstream/src/…`, from the committed tarball `proof-sdk-<commit>.tgz`, whose `exports` give Bun and Vite the sources and tsc generated declarations, since the sources do not type-check.
  An import the tarball does not export yet means repacking it.

- A fix to the editor's or a parser's dependency is a patch in the root `patchedDependencies`.
  The micromark tokenizer used by `src/directive-container.ts` must provide `_closeFlow` and `resolveAll` across upgrades.

- Only a list says what kind its items are and counts them, and no page corrects the `label` or the `listType` of an item that is in the shared document.
  `src/lib.ts` leaves out Milkdown's `syncListOrderPlugin`, which corrects them together with the person's own edit: y-prosemirror then no longer recognizes the list and writes the blocks above it anew, and what another page types there at that moment is lost.
  A copy, a cut and a drag give each item the `listType` of the list that it leaves, because ProseMirror puts a bullet list around items that arrive without one (`src/copied-items.ts`).
  That bullet list becomes a numbered one when all its items are numbered and it has no block id yet.
  A list that has a block id never changes its type: Yjs stores that as a new list, and two pages that do it at once leave two.

- React and the editor stack (`prosemirror-*`, `yjs`, `y-prosemirror`, `y-protocols` and `@milkdown/*`) use one range per package from the root `package.json`'s `catalog`.
  Every workspace declares those packages with `catalog:`.

- The host can request a reconnect when a document's window gains focus, so a waiting retry or a socket that stopped answering cannot leave a rebuilt document stale.
  The transport requests the same itself as its page becomes visible, since a tab can come to the front without a window focus.
  The transport keeps ownership of the socket and pending edits: with no socket open or handshaking it dials at once while retries are wanted.
  A focus replaces a socket at once where the time for its handshake or its first message is up, and otherwise when that time ends; a later focus does not put that off, and with no focus this timing replaces nothing.
  The server loads the document before it accepts the socket, and a healthy load can take a minute, so each handshake a focus replaces gives the next one twice its time, up to a bound, until an admission puts the first time back.
  Any message ends the time for the first one.
  The server sends its `SyncStep1` as it accepts the socket, ahead of the document, so that time cuts off no document on its way, and a focus leaves an admitted socket alone until its document is there.
  It asks an admitted and synced socket one question, and replaces it only when nothing arrives in two seconds, because each needless redial makes the server settle the document of its last page and hides the reader's cursor from others.
  That time starts again where unsent bytes left the socket meanwhile, because the connection is alive and the server answers only after the edit in front of the question.
  A focus while the first message is awaited gives only the rest of that message's time, which starts again in the same way; where no time is left, it replaces the socket at once, also while bytes leave it.
  A replacement keeps the document, awareness and pending edits, takes the old socket's listeners off first, ignores what that socket still reports, and leaves the random retry as fallback.

- No path deletes an unsent edit the page cannot send: a row that no longer fits the document is marked parked, a row of a removed document and a row below the document's count of deletes are kept as they are, and only the person's Discard, an acknowledgement or an applied restore deletes a row (`src/pending-edits.ts`).
  A copy of the whole document that shares no client with the document is set aside, since it would add the old text a second time (`ofAnotherHistory`, `src/parking.ts`).
  Rows are keyed by the document's id behind `"\u0001"`, out of the reach of an older build's tab, which deletes rows in `[id] .. [id, []]`; this build reads both forms.
  A row records the count of the document's deletes and the signed-in login, and a row of another login is neither restored nor counted.
  A store keeps the count it reports after every stored and acknowledged row in memory (`src/pending-count.ts`), from one read of the document's rows, and changes it with its own records and clears, so a keystroke reads no row.
  It counts a record only once its write commits, and a page gives no report while any of its writes is out, so no report shows an edit as saved before the store holds it or after the store refused it.
  It reads the rows again where it cannot follow a change: its drop or park, a clear it refused, an admission, and a write another store makes, which makes this tab's other stores of the document let go of their counts as it is asked for, and tells them, and other tabs on the `dispatch-pending-edits` broadcast channel, once every write then in flight for the document has settled (`src/pending-notices.ts`).
  A tab of an earlier build (v36.7.0, v37.0.0) tells no tab of its writes: while the last read held a row of its form, every tally reads the rows again, and a row such a tab adds to a document that held none is counted from the next admission.

- The Yjs document that a page shows comes from `createProofDoc` (`src/proof-doc.ts`), which keeps Yjs from deleting a format mark that covers no text after a change from elsewhere.
  The text of such a mark can be in the next update, and the page would send the deletion as its reader's edit.
  The server leaves those marks alone too: a page that does so beside a server that does not puts a mark back onto one that the server has deleted, and stores nothing.
  The copies in `src/parking.ts` and `src/pending-sync.ts` need no such care: Yjs tidies only a text that stood before the change, a copy that the page sends is loaded in one, and the others send nothing.

- A page that waits for its document gives up a connection that brought no whole message for 30 seconds, and waits twice as long on each one after that, up to five minutes (`src/transport.ts`).
  What a page missed comes in one message, so the longest wait stays above the time that the server allows for one message (`peerWriteTimeout` in `packages/envoy/internal/dispatch/docs/write_queue.go`).
  The first wait stays short, because a connection that died without a close looks the same as a slow one.
  A connection that a focus replaced lengthens no later wait.

- A page that has its document also gives up a connection after 30 silent seconds, since even a quiet one hears the echo of its own presence, which it renews every 15 seconds.
  A browser runs the timers of a hidden page about once a minute, the renewal and the check for silence together, so a hidden page waits three minutes (`HIDDEN_SILENCE_TIMEOUT_MS` in `src/transport.ts`).
  A hidden page that has sent an edit and has no answer to it keeps the 30 seconds, so the edit goes out again on the next connection.
  A read-only connection answers no edit, so it has the three minutes, or a kept edit would end each connection there.
  A page that becomes visible asks its connection one question, and the silence from before does not count.

- The editing session owns a document's typed input, above the editor view (`src/editing-session.ts`):
  a host opens each connection and mounts each view through it, and a view goes only through it, so a teardown cannot drop input the editor has not read.
  Before a view goes, the session has it take that input, an open composition, a DOM change ProseMirror's observer has not read, a paste the editor put off past a composition and a paste whose event carried no clipboard data, caught and not yet read (`src/composition-paste.ts`), among it, through the construction's `saveInputBeforeTeardown` (`src/flush-input.ts`), which reads `EditorView`'s undeclared DOM observer, whose members `tests/flush-input.test.ts` holds.
  A host that can wait, as after a socket close, tears down once the session's save settles.
  A host that cannot, as on an unmount, only starts the save:
  its row is still stored, because the store's close is queued after each write already asked of it (`src/pending-sync.ts`, `destroy`).
  The transport's `saved` answers what the store holds:
  an edit whose write the store refused, or that a browser with no store holds, and that no acknowledgement has cleared, is the document's unsaved input, which the session keeps, with its text, for the life of the page, after the view and the connection.
  A host shows it as not saved, with its text to copy, never as saved.
  A reload the page starts on its own (a failed chunk; a build Dispatch retired, only while the page is hidden and holds nothing a reload would lose) waits for every open session's save (`saveEverySessionBeforeUnload`), and a Reload a person presses does not go ahead while the page shows unsaved input of any document (`anyUnsavedInput`), since the reload would end the only place that input shows; a press after the input is saved, or after the reader discards it, does go ahead.
  A link a person follows leaves the page as any navigation does, a hash-only link inside a dialog that reloads the page included (`new-page-parameter.tsx`), and the `pagehide` copy below keeps its input.
  A page being left (`pagehide`) cannot wait:
  each session's view takes its unread input and its write starts, and each edit no store is known to hold, a refused one included, is kept in `localStorage` under a key of its own (`src/unload-fallback.ts`), since nothing promises that a browser commits an IndexedDB write started then.
  Where `localStorage` refuses an edit's write (a full quota), the page logs it and keeps no later edit of that connection's run of that document, each of which builds on the refused one; every other run is still kept.
  A connection a session closed counts too until an answer for it holds no unsaved input, so input a socket close or the switch to the deleted page left as not saved is kept as well.
  The next load moves those edits into the store once (`keptInputMoved`), before any reader of saved rows reads and before a document opens, and removes only the keys it read and recorded.
  Two tabs that load at once move the same edits under the same client:
  a record that meets a row under its key counts as recorded where a row of the document holds the edit, and is made again on a store opened afresh where none does, so neither tab shows an edit the other stored as not saved.
  A browser with no IndexedDB holds each such edit in the page's memory instead, as a row of its document beside the rows the page types (`keepUnloadRowInMemory`):
  the document's admission sends it as it sends those, a row it cannot apply parks and is listed with the kept rows, and its key goes only as the row does, at the server's answer 1 to a frame that carried it or at the person's Discard.
  An edit the store will not take at that load keeps its key for a later load and shows as not saved on its document's page, with its text to copy, to the login that typed it alone (`showKeptInputNotSaved`), as a store's rows show.

- A host that leaves while an upload of its text is out holds the session (`hold` in `src/editing-session.ts`).
  The view and the connection then stay open, out of the page, until the last hold is let go, so the answer still reaches the text.
  What the view draws at the end of the page's body does not leave with the host, so a close that waits shuts the Link box at once (`closeLinkBox`).

- A handler of Enter, `beforeinput` or `compositionstart` finds the selection that the browser shows.
  ProseMirror reads the browser's selection at `selectionchange` and at most keys, but text from an input method, an emoji picker or dictation can come before both, right after a click, and so can the Enter of an input method.
  A handler that acts on the selection from before the click deletes what was selected then, so `src/caret-before-input.ts` has ProseMirror read it in a capture listener, before every handler.

- A selection stays through another page's change only while each end stands in the block that it stood in (`restoreRelativeSelection` in the patch of `y-prosemirror`).
  That holds for text and for a picture selected whole; a block selected whole is known by its own `blockId` alone, because the block around it can get another id.
  Selected table cells are not selected again: after any change of another page, only the text of the cell where the selection ended stays selected, under the same rule.
  The Yjs item at an end does not tell, because a move inside one list is written into the items that are there already, so the `blockId` decides.
  Where another page deleted or moved that block, a caret goes near the place, in text, so the next letter replaces no block that the person did not select.
  What another page puts between two ends that both stay is selected too, and the page shows it so.

- A caret stays behind what stands before it when somebody else writes there, and so does the later end of a selection (`placeOfAnEnd`, `src/caret-through-their-changes.ts`).
  Yjs keeps a place by what stands behind it.
  Two who type at one place would then each be carried along behind the other's last letter, and their words would be torn.
  Behind its own last letter each goes on where it wrote, and both words stay whole, in whichever order.
  The earlier end of a selection stays in front of its first letter, so a selection holds its words and no others, and the next key takes those alone.

- The selection that a person's own edit saves with its step of the shared Undo is held in the same way, so the one that comes back holds no letter that somebody else has written behind it since (`holdThePlaceOfAnUndo`, `src/caret-through-their-changes.ts`).
  The step that an Undo or a Redo itself saves, and the two places that a list key saves, are not held.
  The page holds it once, as it writes the step: a view that is updated without a change writes again, and by then the step's own words are gone.
  A bare caret keeps the place that y-prosemirror saves, because one held in front of somebody else's words makes the next key write those words anew, and what is typed into them at that moment is lost.
  An error while it holds a place is caught: Yjs calls `beforeTransaction` outside its own `try`, so an error there leaves the document's transaction open, and the page sends nothing any more.

- What a page writes goes into Yjs at the caret, also beside an equal letter (`textChange` in the patch of `y-prosemirror`).
  A comparison of two texts cannot tell a space typed in front of a space from one typed behind it, and the caret stays behind the letter that the page wrote.
  Where the caret stands in another text, or the letters do not fit it, the comparison is y-prosemirror's own.
  What is typed goes in with its marks, and several runs, as in a paste, go in together and are marked after.
  The marks of the whole text are written again only where one is wrong still, because a format item that one page rewrites loses its end when another page deletes its own.

- A host that builds an editor again takes the cursor's place from the old construction (`cursorPlace`) before that goes, and gives it to the new one with each batch that it draws (`onBatch`), or to its handle (`returnCursor`).
  The answer says that the cursor is back, that its place is gone, or that the text does not take it yet, because its block is still to be drawn or the text is only read.
  While the text is being drawn there is no binding of y-prosemirror's own, so the place is read and found by the mapping that the build keeps of the blocks that it has drawn (`src/progressive-build.ts`).
  The place is a pair of Yjs relative positions with the id of the block at each (`src/cursor-place.ts`): a number would point elsewhere once others have written, and an upload writes other blocks into the elements that are there, so that a position alone can stand in another block.
  For a selected node the place names the node itself, because the position before a picture that follows a word names the end of that word, which stays where the picture is deleted.
  A selected node without an id of its own, such as a picture, comes back only where a node of its type and attributes stands (`leaf`); an attribute that is `null` counts as empty, because y-prosemirror writes no `null`.
  A selection comes back only as what it was, a block as that block, cells as cells and the whole document while nothing stands before or after what was selected.
  Else, and where its block is deleted or never reached the new copy, the place is gone, and the editor takes no focus.
  The editor takes the focus before the selection, because ProseMirror scrolls to no selection in an editor without it.

## Build and deploy

The entries have no build step: `exports` serves `src/*.ts`, which Bun runs and Vite bundles into the web app.
`bun run build-engine-bundle --out <path>` builds the engine's file, which `exports` does not serve.
`scripts/engine-answers.ts` writes what the engine's file answers under Bun, which the server compares with its own answers.
The package is private.

## Where to start

- `src/lib.ts`: the editor and its handle.

## Component notes

The notes in `.dispatch/architecture/` at the repository root that describe this package and what it serves:

- `.dispatch/architecture/proof-editor.md`: the document editor.

- `.dispatch/architecture/dispatch-web.md`: the web app.

- `.dispatch/architecture/dispatch-pmdoc.md`: the Go document schema.
