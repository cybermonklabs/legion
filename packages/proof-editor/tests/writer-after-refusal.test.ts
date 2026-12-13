/**
 * A write the writer refuses partway leaves nothing for the next write of the same engine. Each
 * assembly writes through one Milkdown `SerializerState`, which a refused write once left holding
 * the document's root and the blocks it had written, so the next write answered them ahead of its
 * own document: the server stored one caller's text in another's document. The headless engine
 * refuses a typed block with no id, as the server's writes meet one, and so does the live editor's
 * save, whose writer is the same function, of a peer's block that no local edit gave an id.
 */

import { expect, test } from "bun:test";
import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture.js";
import { withMarksEditor } from "./marks-editor.js";

const paragraph = (text: string) => ({ type: "paragraph", content: [{ type: "text", text }] });

test("a write after a write refused for a typed block with no id writes its own document alone", async () => {
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const refused = engine.schema.nodeFromJSON({
    type: "doc",
    content: [
      paragraph("Written before the refusal."),
      { type: "callout", attrs: { kind: "note" }, content: [paragraph("No id.")] },
    ],
  });
  expect(() => engine.serializeMarkdown(refused)).toThrow(
    'typed block "callout" is missing blockId'
  );
  const next = engine.schema.nodeFromJSON({ type: "doc", content: [paragraph("The next write.")] });
  expect(engine.serializeMarkdown(next)).toBe("The next write.\n");
});

test("the live editor's save after a save refused for a block with no id writes the document it holds", async () => {
  await withMarksEditor(
    'Saved before the refusal.\n\n:::callout{#c1 kind="note"}\nBody.\n:::\n',
    ({ handle, view }) => {
      const at = view.state.doc.child(0).nodeSize;
      const callout = view.state.doc.child(1);
      expect(callout.type.name).toBe("callout");
      // A load's transaction, which the block-id plugin stamps nothing in, as it stamps nothing in
      // a peer's change: the callout keeps no id.
      view.dispatch(
        view.state.tr
          .setNodeMarkup(at, undefined, { ...callout.attrs, blockId: null })
          .setMeta("document-load", true)
      );
      expect(() => handle.getMarkdown()).toThrow('typed block "callout" is missing blockId');
      handle.setMarkdown("The next save.");
      expect(handle.getMarkdown()).toBe("The next save.\n");
    },
    { blockSchema: serverBlockSchema, proofMarks: false }
  );
});
