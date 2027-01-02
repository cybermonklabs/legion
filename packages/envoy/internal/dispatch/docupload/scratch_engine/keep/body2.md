**Outcome:** Where the document editor's code is switched on, an upload hands it only the parts of the text that changed, and stores what a read of the whole text stores.

**Why:** Dispatch's server will read and write documents with the editor's own code. Its parser takes much longer than the Go one for a large document, so an upload of a large document with one changed word must not read all of it. INFRA-8402

**Change:**
- An upload compares its text with the stored text. It reads the blocks that changed, and inside a typed block or a table only the changed blocks or rows.
- In a paragraph of 1 KB or more, it reads the changed words with the words around them.
- Where a part alone could read otherwise than in the document, the upload reads the next larger part, and at last the whole text. A refusal always comes from a read of the whole text, so its words stay the same.
- With the switch off, an upload takes the Go path as before.

**Proven by:** @PROOF@

**Not proven:** @NOT@

## Contract change census

No stored form, endpoint or refusal changes. New is the request `upload stretches` between the server and the editor's code. Its only sender is `internal/dispatch/docupload`, and its only reader is `packages/proof-editor/src/upload-stretches.ts`. Both stand in one image.

Checks: `dispatch results --issue INFRA-8402` at @HEAD@
