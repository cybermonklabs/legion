import { readFileSync } from "node:fs";
const P = process.argv[2], S = process.argv[3] ?? "src";
const { createHeadlessProof } = await import(`${P}/proof-editor/${S}/lib-headless.ts`);
const e = await createHeadlessProof({ blockSchema: JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8")), blockId: () => "b-1" });
const ind = (s: string, p: string, f = p) => s.split("\n").map((l, i) => (i ? (l ? p + l : p.trimEnd()) : f + l)).join("\n");
const items = (n: any, o: any[] = []): any[] => { if (n.type === "list_item") o.push(n); (n.content ?? []).forEach((c: any) => items(c, o)); return o; };
const ctx: Record<string, (s: string) => string> = { bare: (s) => s, quote: (s) => ind(s, "> "), note: (s) => ind(s, "    ", "[^o]: "), "q:note": (s) => ind(ind(s, "    ", "[^o]: "), "> "), "note:q": (s) => ind(ind(s, "> "), "    ", "[^o]: ") };
const left: Record<string, string> = { "- [^n]: ": "- [^n]: ", "- w / [^n]: ": "- w\n  [^n]: ", "- [^n]: [^k]: ": "- [^n]: [^k]: ", "- - [^n]: ": "- - [^n]: ", "- [^n]: p": "- [^n]: p" };
const right: Record<string, string> = { ">": "> q", "+": "+ c", "[^": "[^m]: k", "#": "# h", p: "p", "next": "- z", end: "" };
for (const [ln, l] of Object.entries(left)) for (const inItem of [false, true]) { const cells: string[] = [];
  for (const [cn, c] of Object.entries(ctx)) { let cell = "";
    for (const [rn, r] of Object.entries(right)) { cell += rn + " "; for (const k of [0, 1, 2]) { let m = "r"; try { const s = l + "\n".repeat(k + (r ? 1 : 0)) + r; const its = items(e.parseMarkdown(c(inItem ? ind(s, "  ", "- ") : s)).toJSON()); const sign = (n: any) => String(n?.attrs.spread) === "true" ? "+" : "-"; m = inItem ? sign(its[0]) + sign(its[1]) : sign(its[0]); } catch {} cell += m + (inItem ? "," : ""); } cell += "  "; }
    cells.push(`${cn}: ${cell.trim()}`); }
  console.log((inItem ? "in an item, outer and own: " : "") + ln + "\n   " + cells.join("\n   ")); }
process.exit(0);
