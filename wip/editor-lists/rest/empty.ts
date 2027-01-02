import { readFileSync } from "node:fs";
const P = process.argv[2]; const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const E = await Promise.all(["src", "src-e"].map(async (s) => (await import(`${P}/proof-editor/${s}/lib-headless.ts`)).createHeadlessProof({ blockSchema, blockId: () => "b-1" })));
const shape = (n: any): string => n.type.name === "text" ? JSON.stringify(n.text) : n.type.name.replace("bullet_list", "ul").replace("ordered_list", "ol").replace("list_item", n.attrs.spread === true || n.attrs.spread === "true" ? "LI" : "li").replace("paragraph", "p").replace("blockquote", "q") + (n.childCount ? `(${Array.from({ length: n.childCount }, (_, i) => shape(n.child(i))).join(",")})` : "");
const L = ["- a", "1. a", "- [ ] a"], B = ["- b", "1. b", "- [x] b"]; const T: string[] = [];
for (const i of [0, 1, 2]) { T.push(`${L[i]}\n\n[](/a)\n\n${B[i]}`, `- w\n\n  ${L[i]}\n\n  [](/a)\n\n  ${B[i]}`, `> ${L[i]}\n>\n> [](/a)\n>\n> ${B[i]}`); }
T.push("- [](/a)\n\n  b", "- [](/a)\n\n  b\n\n  c", "- [](/a)\n\n  > b", "- [](/a)\n\n  - b", "- [](/a)\n\n  [](/a)\n\n  - b", "- [](/a)\n\n  ***", "- [](/a)\n\n  # h", "- [](/a)\n\n  ```\n  x\n  ```", "- [ ] [](/a)\n\n  b", "[](/a)\n\na", "a\n\n[](/a)\n\nb", "[](/a)\n\n[](/a)", "> [](/a)\n>\n> a", "- a\n\n  [](/a)", "- a\n\n  [](/a)\n\n- b", "- [](/a)\n\n  b\n- c", "[^f]: [](/a)\n\n    b", ":::callout{}\n[](/a)\n\nb\n:::");
for (const t of T) { const d = E[0].parseMarkdown(t); console.log(JSON.stringify(t), "\n   ", shape(d)); E.forEach((e: any, i: number) => { const w = e.serializeMarkdown(d); const r = e.parseMarkdown(w); console.log(i ? "  new" : "  now", JSON.stringify(w), "\n     ", shape(r)); }); }
process.exit(0);
