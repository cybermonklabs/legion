/**
 * The attributes the editor derives from the document rather than takes from a person, by the node
 * that carries them. Milkdown's `syncHeadingIdPlugin` slugs every heading's id from its text as it
 * loads the document, and its `syncListOrderPlugin` labels every ordered list item with its number
 * and types it as ordered on the first caret move or edit. No rendering carries either, so the
 * server settles an update that changes only these without a version (envoy's
 * `TestAttributesTheEditorDerivesSettleWithoutAVersion`), and the next load derives them again.
 * The pending-edit store (`./pending-sync.ts`) and the browser suite's visual write guard
 * (Dispatch's `e2e/visual-guard.ts`) both read an update by this table, through
 * `./sync-wire.mjs`.
 *
 * The list item's entry is also what y-prosemirror's diff leaves out of its match: the list item's
 * spec lists it as `derivedAttrs` (`./empty-list-paragraph.ts`), which
 * `patches/y-prosemirror@1.3.7.patch` reads. The server stores every list item labelled `•` and
 * typed `bullet`, so a page's first edit beside an ordered list reaches the diff with labels that
 * differ from the stored ones, and a diff that compared them matched the list from neither side
 * and rewrote another paragraph's element in place of the one deleted. The diff still writes the
 * labels of a child it matches with them left out, so they reach Yjs as every attribute of an
 * element the diff updates does. A heading's `id` stays in the match: `syncHeadingIdPlugin` writes
 * it in a transaction of its own as a document loads and after each change of the heading's words,
 * so the stored and the editor's ids agree whenever a later edit is diffed, and
 * `tests/progressive-build.test.ts` relies on that id reaching Yjs.
 *
 * Plain JavaScript that imports nothing, with its declarations beside it
 * (`./derived-attributes.d.ts`): `./sync-wire.mjs`, which Node loads for the browser suite,
 * re-exports it, and the schema reads it without loading the collaboration modules that
 * `./sync-wire.mjs` re-exports, which the display entry must not hold.
 *
 * @type {Record<string, readonly string[]>}
 */
export const DERIVED_ATTRIBUTES = {
  heading: ["id"],
  list_item: ["label", "listType"],
};
