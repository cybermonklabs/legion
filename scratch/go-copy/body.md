**Outcome:** Dispatch's Go server reads the last Markdown forms that it read otherwise than the editor, and stores four kinds of document that it refused, because its own text of them read back as another document.

**Why:** The server and the browser each read and write Markdown with code of their own. They still gave two documents for some texts (INFRA-10563, causes 21 to 25, 27 and 29 of its plan), and a page that held three nested empty bullets could not be saved.

**Change:**
- A `[x]` on the line below its bullet is a checkbox only where the item's text starts there, and `[` and `]` on two lines are a checkbox. A dash or a number alone right after a link definition is text, as after a paragraph. The title of a used definition over two lines keeps no indentation.
- A comment, a message or an older version no longer shows the line of a link definition that a link or a picture uses. A definition that nothing uses stays, with its web address as a link, and its item has the spacing that a stored document has.
- Three or more nested empty bullets are written with the outer bullet on a line of its own. After a paragraph of an item, a list that opens with an empty list gets a blank line before it.
- A heading whose comment, tag or code runs over two lines is written with an underline at levels 1 and 2, and on one line at levels 3 to 6, as a heading with a hard break is.
- Code over two lines whose fence of three or more backticks would stand at a line's start gets the shortest fence that it does not hold.
- `RendererVersion` is 15 and `DisplayTreeVersion` is 13.

**Proven by:**
- `TestReadsAsTheEditor` (18 texts: what a write stores, what Dispatch shows, and the task count) and `TestWritesReadBack` (9 documents that `Render` writes and `Parse` and a write read back as equal). On the code of 3e0f77b897b1, 21 of the first 23 rows failed.
- @@COUNTS@@

**Not proven:**
- Code that holds runs of one and of two backticks and a line break can still be refused. Only the page can make it, and no form with a shorter fence exists.
- A U+FEFF right inside bold, italic or strikethrough still reads as stars in the editor.

## Contract change census

Two contracts change: the Markdown that the server writes for the documents of causes 23 to 25, and the tree that it gives for a text that holds a link definition.

- Producers: `Render`, and `ReadForDisplay` with `DisplayJSON` and `DisplayJSONBounded`.
- Readers of the text: `Parse` and `ParseForWrite`, and the editor's engines, which read each of these texts as the document it came from. A text that an older build wrote keeps its stamp, and `OtherRenderer` reads it as before. No stored version changes until someone edits its document.
- Readers of the tree: `texttrees`, `core/block_footnotes.go`, `graph/definitions.go`, `going/chips` and the web app. Each draws whatever nodes the tree holds, and no node is new.
- What search finds does not change: it takes the definitions out of its own parse before the display settles them.
- Order of release: none. The server fills the trees of version 13 in a partition of their own, and the running release keeps reading those of version 12.
- Searches: `git grep -nE "DisplayTreeVersion|RendererVersion"` and `git grep -nE "ReadForDisplay\(|CountTasksMarkdown\(|readLinkDefinitions\("` over `packages/envoy` without tests, and `display_tree` over `packages`.

## Verification

@@VERIFY@@

Checks: `dispatch results --issue INFRA-10563` at @@HEAD@@. No check of the issue applies to this branch.
