import { readFileSync } from "node:fs";
const [P, ...srcs] = process.argv.slice(2); const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const deep = (n: number, v: string) => Array.from({ length: n }, (_, i) => "  ".repeat(i) + "- a").join("\n") + "\n" + "  ".repeat(n) + "- " + v + "\n" + Array.from({ length: n }, (_, i) => "  ".repeat(n - i) + "p").join("\n\n");
const T: Record<string, string> = { "4,000 items of <b> and a paragraph": "- - <b>\n\n  p\n".repeat(4000), "40 levels around 100 kB of HTML": deep(40, "<b " + "x".repeat(100000) + ">"), "40 levels around 2,000 lines of HTML": deep(40, "<!-- " + "x\n".repeat(2000).replaceAll("\n", "\n" + "  ".repeat(41)) + "-->") };
for (const s of srcs) { const e = await (await import(`${P}/proof-editor/${s}/lib-headless.ts`)).createHeadlessProof({ blockSchema, blockId: () => "b" }); for (const [k, v] of Object.entries(T)) { const d = e.parseMarkdown(v); e.serializeMarkdown(d); const t = performance.now(); e.serializeMarkdown(d); console.log(s, k, Math.round(performance.now() - t) + " ms"); } }
process.exit(0);
