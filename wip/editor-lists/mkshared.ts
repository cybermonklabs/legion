import { readFileSync, writeFileSync } from "node:fs";
const P = process.argv[2]; const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const e: any = await (await import(`${P}/proof-editor/src/lib-headless.ts`)).createHeadlessProof({ blockSchema, blockId: () => "b-1" }); const S = e.parseMarkdown("x").type.schema;
const p = (t?: string) => (t ? { type: "paragraph", content: [{ type: "text", text: t }] } : { type: "paragraph" }); const q = (...c: any[]) => ({ type: "blockquote", content: c });
const li = (spread: boolean, ...c: any[]) => ({ type: "list_item", attrs: { label: "•", listType: "bullet", spread, checked: null }, content: c }); const ul = (...c: any[]) => ({ type: "bullet_list", attrs: { spread: false }, content: c });
const fn = (...c: any[]) => ({ type: "footnote_definition", attrs: { label: "n" }, content: c });
const first = (t: string) => e.parseMarkdown(t).toJSON().content[0]; const table = first("| t |\n| - |"); const panel = (...c: any[]) => ({ ...first(":::callout{}\nx\n:::\n"), content: c });
const rows: [string, any, string][] = [
  ["two quotes in an item that is not spaced", ul(li(false, p("a"), q(p("b")), q(p("c")))), "- a\n  > b\n\n  > c\n"],
  ["two quotes in an item of a quote, the first ending in a list", q(ul(li(false, p("a"), q(ul(li(false, p("b")))), q(p("c"))))), "> - a\n>   > - b\n>\n>   > c\n"],
  ["a spaced empty item that ends a quote in a footnote", fn(q(ul(li(true, p())))), "[^n]: > - \n    >\n    >\n"],
  ["a spaced empty item that ends a quote in an item of a footnote", fn(ul(li(false, p("o"), q(ul(li(false, p("w")), li(true, p())))))), "[^n]: - o\n      > - w\n      > - \n"],
  ["a spaced empty item before another item, in a footnote of an item", ul(li(true, p("w"), fn(ul(li(true, p()), li(true, p("a")))))), "- w\n\n  [^n]: - \n      - a\n"],
  ["a paragraph below a list that ends in a table, in a panel of a quote", q(panel(ul(li(false, p("a"), table)), p("z"))), "> :::callout{#b-1 kind=\"note\" title=\"\"}\n> - a\n>   | t |\n>   | --- |\n>\n> z\n> :::\n"],
];
const strip = (x: any): any => { if (Array.isArray(x)) return x.map(strip); if (!x || typeof x !== "object") return x; const { attrs, ...rest } = x; const typed = x.type === panelType; const kept = attrs && Object.fromEntries(Object.entries(attrs).filter(([k]) => typed || k !== "blockId")); return Object.fromEntries(Object.entries({ ...rest, ...(kept && Object.keys(kept).length ? { attrs: kept } : {}) }).sort(([a], [b]) => ORDER.indexOf(a) - ORDER.indexOf(b)).map(([k, v]) => [k, k === "attrs" ? v : strip(v)])); };
const ORDER = ["type", "attrs", "marks", "text", "content"]; const panelType = first(":::callout{}\nx\n:::\n").type;
const out = rows.map(([name, block, server]) => { const doc = S.nodeFromJSON({ type: "doc", content: [block] }); return { name, pm_json: strip(doc.toJSON()), page: e.serializeMarkdown(doc), server }; });
for (const r of out) console.log(r.name, JSON.stringify(r.page), JSON.stringify(r.server), JSON.stringify(strip(e.parseMarkdown(r.page).toJSON())) === JSON.stringify(strip(e.parseMarkdown(r.server).toJSON())) ? "read alike" : "READ OTHERWISE");
writeFileSync(`${P}/envoy/internal/dispatch/pmdoc/testdata/lists-made-in-the-page.json`, `${JSON.stringify(out, null, 2)}\n`); process.exit(0);
