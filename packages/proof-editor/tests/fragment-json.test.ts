import { expect, test } from "bun:test";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import { docJSON, fragmentJSON } from "../src/fragment-json";
import { createHeadlessProof } from "../src/lib-headless";

test("a fragment reads back as the document written into it, each mark under its own name, and the read writes nothing", async () => {
  const { schema } = await createHeadlessProof();
  const ask = (id: string) => schema.marks.dispatchAsk.create({ by: "alice", id });
  const doc = schema.node("doc", null, [
    schema.nodes.heading.create({ level: 2 }, [schema.text("Title")]),
    schema.node("paragraph", null, [
      schema.text("plain "),
      schema.text("bold", [schema.marks.strong.create()]),
      // Two asks over the same words: y-prosemirror stores each under its name and a hash.
      schema.text(" asked twice", [ask("ask-1"), ask("ask-2")]),
    ]),
  ]);
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(doc, ydoc.getXmlFragment("prosemirror"));
  const stored = Y.encodeStateAsUpdate(ydoc);

  const read = docJSON(ydoc);

  expect(Y.encodeStateAsUpdate(ydoc)).toEqual(stored);
  expect(schema.nodeFromJSON(read).eq(doc)).toBe(true);
  expect(read.content?.[1]?.content?.map(({ marks }) => marks?.map(({ type }) => type))).toEqual([
    undefined,
    ["strong"],
    ["dispatchAsk", "dispatchAsk"],
  ]);
  expect(fragmentJSON(ydoc.getXmlFragment("other"))).toEqual({ content: [], type: "doc" });
});
