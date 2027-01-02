**Outcome:** Dispatch's editor shows the text that the server stores for a link definition that nothing uses, a lone carriage return, HTML over two lines and a list item beside a link definition.

**Why:** The browser and the Go server each read Markdown with a parser of their own, and four kinds of text gave two different documents (INFRA-10563, causes 2 to 5 of its plan). The worst lost words: a text such as `[spec]: https://example.com` stood in the stored document, and the editor dropped the line.

**Change:**
- A link definition stays as a paragraph of its source, with its web addresses linked, unless it is the first of its name and a picture, a link that holds text, or a link around one picture uses it. That is the rule of `readLinkDefinitions` in the Go server.
- `\r\n` and a lone `\r` are line endings. A written `&#13;` still gives the character itself.
- An HTML tag or comment over several lines in a paragraph or a heading keeps no indentation on its later lines.
- A list item around a link definition has the spacing that the server gives it after the definition becomes text or goes.
- `packages/proof-editor` no longer imports `remark-inline-links`. Its new `src/link-definitions.ts` does that work, and `mdast-util-gfm-autolink-literal` and `micromark-util-decode-string` become direct dependencies at the versions the lockfile already had.

**Proven by:**
- `tests/reads-as-the-server.test.ts` holds 50 texts with the document that the Go server stored for each. The strict engine, the read-only engine and `setMarkdown` of the live editor read each one as stored. With the sources of 3e0f77b897b1, 8 of its 10 tests fail. The 2 that pass there cover definitions that something uses, which must not change.
- The counts of the comparison over all 113,587 texts of 2 January against 3e0f77b897b1 come as a comment on this pull request.

**Not proven:**
- One difference remains that no cause of the plan names. Where a *used* definition has a title over two lines, such as `[r]: /u (a` and then ` b)`, Go keeps the indentation of the second line in the title and the editor drops it, as Markdown does. This change leaves it alone, because the repair belongs in Go.
- A definition whose address holds a control character (`[x]: a\x01b`) is a definition for Go and plain text for the editor, as before.

## Contract change census

The changed contract is the document that the editor's parse gives for these texts.

- Producers: `parseMarkdown` of `src/lib-headless.ts`, and in `src/lib.ts` the shared parser that a paste uses and `setMarkdown`. All three take their steps from the one list in `src/remark-plugins.ts`.
- Readers: the web app's `features/refs` (`markdown-parse.worker.ts`, `markdown-serializer.ts`), which draws comments and previews with the read-only engine; `packages/dispatch/e2e/engine-reading.ts`; and `pmdoc/gen`. Each takes whatever tree the engine gives, so none needs a change. Search: `parseMarkdown(` in `packages/`, without tests.
- Order of release: none. The server already stores these documents, and stored documents do not change.

## Verification

At 606f5a8b34998c27eeebcc911cc7c023b9386478, in `packages/proof-editor`: `bun test tests/reads-as-the-server.test.ts tests/read-only-directives.test.ts`, 43 pass, 0 fail.

Three tests of `tests/read-only-directives.test.ts` used an unused definition as a last line that draws nothing. They now use the definition, so they still test a last line that draws nothing.

Checks: `dispatch results --issue INFRA-10563` at 606f5a8b34998c27eeebcc911cc7c023b9386478. No check of the issue applies to this branch.
