// rand.ts <packages A> <packages B> <seed> <count>: random nests of lists, quotes, panels and footnotes, written by A and by B
import { readFileSync } from "node:fs";
const [A, B, seed, count] = [process.argv[2], process.argv[3], Number(process.argv[4]), Number(process.argv[5])];
const load = async (P: string) => { const { createHeadlessProof } = await import(`${P}/proof-editor/src/lib-headless.ts`); return createHeadlessProof({ blockSchema: JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8")), blockId: () => "b-1" }); };
const a = await load(A), b = await load(B);
let s = seed >>> 0; const rnd = () => { s = (s + 0x6d2b79f5) >>> 0; let t = s; t = Math.imul(t ^ (t >>> 15), t | 1); t ^= t + Math.imul(t ^ (t >>> 7), t | 61); return ((t ^ (t >>> 14)) >>> 0) / 4294967296; };
const pick = <T,>(x: T[]) => x[Math.floor(rnd() * x.length)]!;
const indent = (ls: string[], first: string, rest: string) => ls.map((l, i) => (i ? (l ? rest + l : rest.trimEnd()) : (first + l)));
const blanks = () => pick([0, 0, 1, 1, 1, 2, 2, 3]);
let notes = 0;
function block(d: number, typed: boolean): string[] {
  const k = d <= 0 ? pick(["p", "p", "h", "e", "def"]) : pick(["p", "p", "l", "l", "l", "l", "q", "q", "c", "f", "h", "code", "hr", "t", "def", "pp", "ol", "html"]);
  switch (k) {
    case "l": case "ol": { const out: string[] = []; const n = pick([1, 1, 2, 2, 3]); for (let i = 0; i < n; i++) { const m = k === "l" ? pick(["- ", "- ", "- ", "* "]) : pick(["1. ", "3) "]); const body = rnd() < 0.15 ? [""] : blocks(d - 1, typed, 3); if (i) out.push(...Array(blanks()).fill("")); out.push(...indent(body, m, " ".repeat(m.length))); } return out; }
    case "q": return blocks(d - 1, typed, 3).map((l) => (l ? `> ${l}` : ">"));
    case "c": return [`:::callout{}`, ...blocks(d - 1, true, 2), ...Array(pick([0, 0, 1, 2, 3])).fill(""), ":::"];
    case "f": return typed ? ["p"] : indent(blocks(d - 1, typed, 2), `[^f${++notes}]: `, "    ");
    case "h": return ["# h"]; case "code": return ["```", "x", "```"]; case "hr": return ["***"]; case "t": return ["| a |", "| - |"]; case "e": return rnd() < 0.5 ? [""] : ["w"];
    case "def": return rnd() < 0.3 ? ["[x]: /u"] : ["[x]"]; case "pp": return ["a  ", "b"]; case "html": return ["<b>"]; default: return [pick(["p", "**b** c", "\\# a **b**"])];
  }
}
function blocks(d: number, typed: boolean, max: number): string[] { const out: string[] = []; const n = pick([1, 1, 2, max]); for (let i = 0; i < n; i++) { if (i) out.push(...Array(blanks()).fill("")); out.push(...block(d, typed)); } if (rnd() < 0.2) out.push(...Array(blanks()).fill("")); return out; }
const J = (d: any) => JSON.stringify(d.toJSON()); const c: Record<string, number> = {}; const keep: Record<string, any[]> = {};
for (let i = 0; i < count; i++) {
  notes = 0; const t = blocks(4, false, 3).join("\n"); let da, db; try { da = a.parseMarkdown(t); db = b.parseMarkdown(t); } catch { c.refused = (c.refused ?? 0) + 1; continue; }
  const rt = (e: any, d: any) => { const w = e.serializeMarkdown(d); let ok = false; try { ok = J(e.parseMarkdown(w)) === J(d); } catch {} return [w, ok] as const; };
  const [wa, oa] = rt(a, da), [wb, ob] = rt(b, db); const k = `${oa ? "right" : "wrong"} -> ${ob ? "right" : "wrong"}${wa === wb ? "" : ", bytes changed"}`; c[k] = (c[k] ?? 0) + 1;
  if (oa && wa !== wb || (!ob)) (keep[k] ??= []).push({ t, wa, wb });
}
console.error(c); for (const [k, v] of Object.entries(keep)) for (const r of v.sort((x, y) => x.t.length - y.t.length)) console.log(JSON.stringify({ k, ...r }));
process.exit(0);
