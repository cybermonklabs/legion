import { test } from "bun:test";
import { createHeadlessProof } from "../src/lib-headless";
test("code before directive lines", async () => {
  const e = await createHeadlessProof();
  const { schema: s } = e;
  const code = (v: string) => s.text(v, [s.mark("inlineCode")]);
  const para = (v: string) => s.node("paragraph", null, [code(v)]);
  const read = (t: string) => { try { return e.parseMarkdown(t); } catch (x) { return `REFUSED ${(x as Error).message.slice(0, 50)}`; } };
  for (const line of [":0{x}", ":a b", ":a{x} b", "::b", ":::note", ":::note{}", ":::", "  ::b", ":::note{} x"]) {
    const v = `a\n${line}`;
    const docs: Record<string, any> = {
      top: s.node("doc", null, [para(v)]),
      quote: s.node("doc", null, [s.node("blockquote", null, [para(v)])]),
      item: s.node("doc", null, [s.node("bullet_list", null, [s.node("list_item", null, [para(v)])])]),
    };
    for (const [where, doc] of Object.entries(docs)) {
      const w = e.serializeMarkdown(doc); const r = read(w);
      console.log(`R ${where} ${JSON.stringify(line)} -> ${JSON.stringify(w)} ${typeof r === "string" ? r : r.textContent === doc.textContent ? "same" : "other " + JSON.stringify(r.textContent)}`);
    }
  }
});
