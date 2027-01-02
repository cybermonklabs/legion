import { readFileSync } from "node:fs";
const P = process.argv[2], S = process.argv[3] ?? "src";
const { createHeadlessProof } = await import(`${P}/proof-editor/${S}/lib-headless.ts`);
const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const e = await createHeadlessProof({ blockSchema, blockId: () => "b-1" });
const ind = (s: string, p: string, f = p) => s.split("\n").map((l, i) => (i ? (l ? p + l : p.trimEnd()) : f + l)).join("\n");
const firstItem = (n: any): any => n.type === "list_item" ? n : (n.content ?? []).map(firstItem).find(Boolean);
const lefts: Record<string, string> = { p: "p", list: "- a", "list, its item +": "- a\n\n  b", quote: "> a", "quote: list": "> - a", "note: p": "[^n]: p", "note: list": "[^n]: - a", "note: none": "[^n]: ", panel: ":::callout{}\np\n:::", "panel: list": ":::callout{}\n- a\n:::", "list: quote": "- > a", "list: note": "- [^n]: p" };
const rights: Record<string, string> = { h: "# h", q: "> q", "+": "+ c", hr: "***" };
const ctx: Record<string, (s: string) => string> = { bare: (s) => s, quote: (s) => ind(s, "> "), note: (s) => ind(s, "    ", "[^o]: "), "q:note": (s) => ind(ind(s, "    ", "[^o]: "), "> "), "note:q": (s) => ind(ind(s, "> "), "    ", "[^o]: "), "q:panel": (s) => ind(":::::callout{}\n" + s + "\n:::::", "> "), "note:panel": (s) => ind(":::::callout{}\n" + s + "\n:::::", "    ", "[^o]: ") };
const wrap: Record<string, (s: string) => string> = { item: (s) => ind(s, "  ", "- "), "item: note": (s) => ind(ind(s, "    ", "[^w]: "), "  ", "- "), "item: panel": (s) => ind("::::callout{}\n" + s + "\n::::", "  ", "- ") };
for (const [wn, w] of Object.entries(wrap)) for (const [ln, l] of Object.entries(lefts)) {
  const cells: string[] = [];
  for (const [cn, c] of Object.entries(ctx)) {
    let cell = "";
    for (const r of Object.values(rights)) { for (const k of [1, 2, 3]) { let m = "r"; try { const it = firstItem(e.parseMarkdown(c(w(l + "\n".repeat(k + 1) + r))).toJSON()); m = String(it.attrs.spread) === "true" ? "+" : "-"; } catch {} cell += m; } cell += " "; }
    cells.push(`${cn} ${cell.trim()}`);
  }
  console.log(wn.padEnd(12), ln.padEnd(17), cells.join(" | "));
}
process.exit(0);
