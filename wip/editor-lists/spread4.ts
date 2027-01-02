import { readFileSync } from "node:fs";
const P = process.argv[2], S = process.argv[3] ?? "src";
const { createHeadlessProof } = await import(`${P}/proof-editor/${S}/lib-headless.ts`);
const e = await createHeadlessProof({ blockSchema: JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8")), blockId: () => "b-1" });
const ind = (s: string, p: string, f = p) => s.split("\n").map((l, i) => (i ? (l ? p + l : p.trimEnd()) : f + l)).join("\n");
const find = (n: any, ty: string): any => n.type === ty ? n : (n.content ?? []).map((c: any) => find(c, ty)).find(Boolean);
const pan = (s: string) => ":::::callout{}\n" + s + "\n:::::", q = (s: string) => ind(s, "> "), note = (s: string) => ind(s, "    ", "[^o]: "), it = (s: string) => ind(s, "  ", "- ");
const ctx: Record<string, (s: string) => string> = { quote: q, note, "q:panel": (s) => q(pan(s)), "note:panel": (s) => note(pan(s)), "panel:q": (s) => pan(q(s)), "q:panel:item": (s) => q(pan("- y\n" + ind(s, "  "))), "q:item:panel": (s) => q(it("y\n" + pan(s))), "note:q:panel": (s) => note(q(pan(s))), "q:note:..q": (s) => q(note(q(s))), "q:panel:q": (s) => q(pan(q(s))), "panel:q:panel": (s) => pan(q(pan(s).replaceAll(":::::", "::::"))) };
const left: Record<string, string> = { "- p": "- p", "- > a": "- > a", "- w, > a": "- w\n  > a", "- > - a": "- > - a", "- > # h": "- > # h", "- > ```": "- > ```\n  > x\n  > ```", "- - > a": "- - > a", "- w, panel": "- w\n  :::callout{}\n  p\n  :::", "- ```": "- ```\n  x\n  ```" };
const right: Record<string, string> = { next: "- z", ">": "> q", "+": "+ c", "#": "# h", p: "p", end: "" };
for (const [ln, l] of Object.entries(left)) { console.log(ln); for (const [cn, c] of Object.entries(ctx)) { let cell = "";
  for (const [rn, r] of Object.entries(right)) { cell += rn + " "; for (const k of [0, 1, 2, 3, 4]) { let m = "rr"; try { const d = e.parseMarkdown(c(l + "\n".repeat(k + (r ? 1 : 0)) + r)).toJSON(); let n = d; if (/item/.test(cn)) n = find(find(d, "list_item"), "bullet_list") ?? d; const u = find(n, "bullet_list"); const s = (x: any) => String(x?.attrs.spread) === "true" ? "+" : "-"; m = s(u) + s(u?.content?.[0]); } catch {} cell += m + " "; } cell += "  "; }
  console.log("   " + cn.padEnd(14) + cell); } }
process.exit(0);
