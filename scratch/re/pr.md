**Outcome:** With `DISPATCH_EDITOR_CODE=on`, Dispatch's server reads and writes Markdown with the document editor's own code, refuses the texts that it refuses today, and spells them as stored texts are spelled. The setting stays off by default, so nothing changes for a user yet.

**Why:** Dispatch reads Markdown twice, once in Go and once in the document editor, and the two can disagree. INFRA-8402 makes the editor's code the one that answers. #22439 put that code into the server, and #22611 made one interface for reading and writing. This pull request connects the two.

**Change:**

- The editor's code answers two new requests. `read-pieces` reads a text or a piece of one: its blocks, the byte where each one stands, its counts, and the first refusal. `write-runs` writes blocks and says whether the text reads back the same.
- It refuses a text with the same kind of error and the same words as the Go code: block HTML, a table row that is too wide, a typed block that is not closed, too many elements, and the rest.
- It also refuses a document that is sent with more than 100 comments, suggestions or asks open at one place, with the words for marks that are nested too deep. The Go code does not refuse that yet; a pull request of its own gives it the same limit. Stored documents are read as before.
- The server's writer leaves out each backslash that the Go code leaves out, and the angle brackets around an address (`pg_textsearch`, `[x]`, `2 * 3`, `https://x.test/a_b`), and writes a rule as `---`. A paragraph, a heading or a table cell of 4 KiB or more keeps every backslash.
- It also writes three things as the Go code does, so that they read back the same: a carriage return that stands alone in code, HTML, front matter or a code span becomes a line feed; an item whose first paragraph is empty starts with its next block beside the marker, and without a checkbox; and no blank line stands behind an empty item inside another item.
- `doctext/editorcode` is the `doctext.Codec` of that code. It checks each part of an answer, and applies the rules of the block schema with `pmdoc`'s own functions. An answer that it cannot check is an error, never a refusal.
- With the setting on, the server, `migrate` and `stored-order` start that codec. A build without V8 still refuses to start with it on.

**In the page's editor too:** the name of a footnote has one spelling, so a reference finds its definition after a save. An address that angle brackets cannot hold, such as `a@-b.test`, is written as a plain link.

@@PROVEN@@

@@NOTPROVEN@@

## Contract change census

The contract is the JSON of two requests and their answers, `read-pieces` and `write-runs` (`packages/contracts/src/dispatch-editor-text.ts`). Both sides run in one server process, from one commit, so no older reader exists and the rollout needs no order.

- **Producer of the requests and reader of the answers:** `packages/envoy/internal/dispatch/doctext/editorcode` (`codec.go`, `wire.go`, `answers.go`). It is new here.
- **Reader of the requests and producer of the answers:** `packages/proof-editor/src/server-text-ops.ts`, over `server-text.ts`. New here; the page does not load it.
- **Tests that send the requests:** `packages/proof-editor/scripts/engine-answers.ts`, `packages/proof-editor/tests/engine-bundle.test.ts`, and `codec_test.go`, `bun_test.go` and `v8_test.go` of `editorcode`.
- **`DISPATCH_EDITOR_CODE`:** its name, values and default stay. `cmd/dispatch` alone reads it, in `boot_config_documents.go`, `document_codec.go`, `settings_editor_code.go` and `startup_preflight.go`. With `on`, a build with the editor's code now starts that codec instead of the Go one. `migrate` and `stored-order` start it with one instance (`commandDocumentCodec`, `envDocumentCodec`).
- **`doctext.EveryEscapeBytes`** is new. A test compares it with `EVERY_ESCAPE_BYTES` of `server-writing.ts`.

Searches over the whole repository without `node_modules`, in `.ts`, `.tsx`, `.go`, `.json`, `.md`, `.bazel` and `.yaml` files: `read-pieces`, `write-runs`, `dispatch-editor-text`, `doctext/editorcode`, `EveryEscapeBytes`, `DISPATCH_EDITOR_CODE`.

## Verification

@@VERIFICATION@@

INFRA-8402's Verification document has no `before_merge` check for this pull request: its checks are about the editor's code, the commit that turns it on, and the deletion of the Go code.

Checks: `dispatch results --issue INFRA-8402`, head `@@HEAD@@`.
