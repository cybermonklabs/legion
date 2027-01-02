import { test } from "bun:test";
import { writeFileSync } from "node:fs";
import { createHeadlessProof } from "../src/lib-headless";
import { serverBlockSchema } from "./block-schema-fixture";
test("grid", async () => {
  const e = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const s = e.schema; const out: any[] = [];
  const strip = (d: any) => JSON.stringify(d.toJSON(), (k, v) => (/id$/i.test(k) ? undefined : v));
  const wraps: Record<string, (p: any) => any[]> = {
    top: (p) => [p], quote: (p) => [s.node("blockquote", null, [p])],
    item: (p) => [s.node("bullet_list", null, [s.node("list_item", null, [p])])],
    qitem: (p) => [s.node("blockquote", null, [s.node("bullet_list", null, [s.node("list_item", null, [p])])])],
    itemq: (p) => [s.node("bullet_list", null, [s.node("list_item", null, [s.node("paragraph", null, [s.text("z")]), s.node("blockquote", null, [p])])])],
  };
  const forms = [":0{x}", ":a b", ":a{x} b", "::b", ":: b", "::", ":::", ":::note", ":::note{}", "::::", ":", ":-)", "--c", "#c", "+ c", "1. c", "2) c", "=", "| c", "<c", "<div>", "> c", "```", "c", "~~~", "***", "[^a]: b", "[a]: b", "\\:::b", "$$", "&nbsp;"];
  const code = (v: string) => s.text(v, [s.mark("inlineCode")]);
  for (const [w, wrap] of Object.entries(wraps)) for (const f of forms) for (const ind of ["", " ", "   ", "    ", "\t"]) for (const nl of ["\n", "\r\n"]) for (const shape of ["p", "text", "two"]) {
    const v = `a${nl}${ind}${f}`;
    const p = s.node("paragraph", null, shape === "p" ? [code(v)] : shape === "text" ? [s.text("q "), code(v), s.text(" {r}")] : [s.text("q "), code(v), s.text(" :"), code(`{r}${nl}::s`)]);
    const doc = s.node("doc", null, wrap(p)); let t: string, back: string;
    try { t = e.serializeMarkdown(doc); } catch (x) { t = "THROW " + x; }
    try { back = strip(e.parseMarkdown(t)) === strip(doc) ? "same" : "other"; } catch { back = "refused"; }
    out.push({ k: `${w}|${JSON.stringify(ind + f)}|${JSON.stringify(nl)}|${shape}`, t, back });
  }
  writeFileSync(process.env.GRID_OUT!, JSON.stringify(out));
}, 600000);
