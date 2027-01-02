import { test } from "bun:test";
import { createHeadlessProof } from "../src/lib-headless";
import { serverBlockSchema } from "./block-schema-fixture";
const TEXTS = [
  "\\a*_*","\\a**_**","\\\\\\a*_*","# \\a*_*","| \\a*_* |\n| - |","\\a**b**","\\a*b* c*_*","*a\\ &#32;*b","*_*\\a","a\\&#32;*_*","**a\\&#32;**b","\\a~~_~~","\\a<!-- -->*_*","\\&#120;*_*","\\a[*_*](u)","a&#92;b*_*","\\\\*_*", "- \\a*_*","[^a]: \\a*_*","\\a*_*\\b*_*",
  "😀*_*","*_*😀","**😀&#32;**b","\\😀*_*","a😀**_**b",
  "a&#13;b","a&#13;","&#13;a","# a&#13;b","**a&#13;b**","[a&#13;b](u)","![a&#13;b](u)",'[a](u "b&#13;c")',"| &#13; |\n| - |","[a](<u&#13;v>)","`a\rb`","a&#13;&#10;b","[^a&#13;b]: c\n\nd[^a&#13;b]","![a](u \"b&#13;c\")","<a@b.c>&#13;",
  "&#xFEFF;a","&#xFEFF;# a","&#xFEFF;**a**","&#xFEFF;","&#xFEFF;&#xFEFF;a","# &#xFEFF;a","- &#xFEFF;a","a&#xFEFF;","> &#xFEFF;a","&#xFEFF;- a","&#xFEFF;\\\nb",
];
test("explore", async () => {
  const e = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const strip = (d: any) => JSON.stringify(d.toJSON(), (k, v) => (/id$/i.test(k) ? undefined : v));
  for (const t of TEXTS) { let d: any; try { d = e.parseMarkdown(t); } catch (x) { console.log("R input-refused", JSON.stringify(t)); continue; }
    const w = e.serializeMarkdown(d); let r: any; try { r = e.parseMarkdown(w); } catch { r = undefined; }
    console.log(`R ${r === undefined ? "REFUSED" : strip(r) === strip(d) ? "ok" : "BAD"} ${JSON.stringify(t)} -> ${JSON.stringify(w)}`); }
});
