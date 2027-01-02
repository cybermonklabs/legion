import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";
const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
const strip = (v: unknown) => JSON.stringify(v, (k, x) => (["blockId", "marker"].includes(k) ? undefined : x));
for (const text of ["_a_**!b**", "*se&#101;***\"Launch\"**", "**Not&#101;***(new)*", "**`a`***&#98;*"]) {
  const doc = engine.parseMarkdown(text);
  await withMarksEditor(text, ({ view, handle }) => {
    const page = handle.getMarkdown(), server = engine.serializeMarkdown(doc);
    console.log("FOUR", JSON.stringify({ text, page, server, page_read_back: strip(engine.parseMarkdown(page)) === strip(view.state.doc.toJSON()) || strip(engine.parseMarkdown(page)) === strip(doc), server_read_back: strip(engine.parseMarkdown(server)) === strip(doc) }));
  }, { blockSchema: serverBlockSchema });
}
