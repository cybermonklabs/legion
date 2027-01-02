import { readFileSync } from "node:fs";
const P = process.argv[2], S = process.argv[3] ?? "src";
const { createHeadlessProof } = await import(`${P}/proof-editor/${S}/lib-headless.ts`);
const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const e = await createHeadlessProof({ blockSchema, blockId: () => "b-1" });
const shape = (n: any): string => n.type === "text" ? n.text : n.type + (n.attrs?.spread !== undefined ? (String(n.attrs.spread) === "true" ? "+" : "-") : "") + (n.content ? "(" + n.content.map(shape).join(",") + ")" : "");
const ind = (s: string, p: string, f = p) => s.split("\n").map((l, i) => (i ? (l ? p + l : p.trimEnd()) : f + l)).join("\n");
const inner: Record<string, string> = {
  "note: one": "[^n]: p", "note: two": "[^n]: p\n\n    q", "note: none": "[^n]: ", "note: head, two": "[^n]: # h\n\n    p",
  "note: panel, two": "[^n]: :::callout{}\n    p\n\n    q\n    :::", "note: list, spaced": "[^n]: - a\n\n    - b", "note: quote, two": "[^n]: > a\n    >\n    > b", "note: code with a blank": "[^n]: ```\n    a\n\n    b\n    ```",
  "panel: one": ":::callout{}\np\n:::", "panel: two": ":::callout{}\np\n\nq\n:::", "panel: none": ":::callout{}\n\n:::", "panel: note, two": ":::callout{}\n[^n]: p\n\n    q\n:::", "panel: list, spaced": ":::callout{}\n- a\n\n- b\n:::", "panel: quote, two": ":::callout{}\n> a\n>\n> b\n:::",
  "code with a blank": "```\na\n\nb\n```", "html with a blank": "<!--\na\n\nb\n-->", "quote: two": "> a\n>\n> b",
};
for (const [n, t] of Object.entries(inner)) {
  const item = ind(t, "  ", "- ");
  const rows: string[] = [];
  for (const [c, f] of Object.entries({ bare: (s: string) => s, quote: (s: string) => ind(s, "> "), note: (s: string) => ind(s, "    ", "[^o]: "), panel: (s: string) => "::::callout{}\n" + s + "\n::::" }))
    for (const [b, x] of [["next item", "\n- z"], ["one blank, item", "\n\n- z"], ["end", ""]] as const) {
      let d: any; try { d = e.parseMarkdown(f(item + x)).toJSON(); } catch { rows.push(`${c}/${b}:refused`); continue; }
      const s = shape(d); const m = s.match(/list_item([+-])/); const l = s.match(/bullet_list([+-])/);
      rows.push(`${c}/${b}:${l?.[1] ?? "?"}${m?.[1] ?? "?"}`);
    }
  console.log(n.padEnd(26), rows.join("  "));
}
process.exit(0);
