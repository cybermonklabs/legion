// empties.ts <schema packages> <seed> <count> <src before> <src now>: nests full of empty paragraphs, judged by R2: an empty paragraph beside another block may go
import { readFileSync } from "node:fs";
const [S, seed, count, ...srcs] = process.argv.slice(2);
const blockSchema = JSON.parse(readFileSync(`${S}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const E: any[] = await Promise.all(srcs.map(async (d) => (await import(`${d}/lib-headless.ts`)).createHeadlessProof({ blockSchema, blockId: () => "b-1" })));
let s = Number(seed) >>> 0; const rnd = () => { s = (s + 0x6d2b79f5) >>> 0; let t = s; t = Math.imul(t ^ (t >>> 15), t | 1); t ^= t + Math.imul(t ^ (t >>> 7), t | 61); return ((t ^ (t >>> 14)) >>> 0) / 4294967296; };
const pick = <T,>(x: T[]) => x[Math.floor(rnd() * x.length)]!;
const E0 = "[](/a)"; let notes = 0;
function block(d: number, typed: boolean): string[] {
  const k = pick(d <= 0 ? ["p", "e", "e", "h"] : ["p", "e", "e", "e", "l", "l", "l", "ol", "t", "q", "f", "c", "h", "hr", "code"]);
  const item = (m: string) => blocks(d - 1, typed, 3).map((l, i) => (i ? (l ? " ".repeat(m.length) + l : "") : m + l));
  switch (k) {
    case "e": return [E0]; case "h": return ["# h"]; case "hr": return ["***"]; case "code": return ["```", "x", "```"];
    case "l": return pick([1, 1, 2]) === 2 ? [...item("- "), ...(rnd() < 0.5 ? [""] : []), ...item("- ")] : item(pick(["- ", "* "]));
    case "ol": return item("1. ");
    case "t": return item("- ").map((l, i) => (i ? l : l.replace(/^- /, "- [ ] ")));
    case "q": return blocks(d - 1, typed, 3).map((l) => (l ? `> ${l}` : ">"));
    case "f": return typed ? ["p"] : blocks(d - 1, typed, 2).map((l, i) => (i ? (l ? `    ${l}` : "") : `[^f${++notes}]: ${l}`));
    case "c": return [":::callout{}", ...blocks(d - 1, true, 2), ":::"];
    default: return [pick(["p", "w"])];
  }
}
function blocks(d: number, typed: boolean, max: number): string[] { const out: string[] = []; const n = 1 + Math.floor(rnd() * max); for (let i = 0; i < n; i++) { if (i) out.push(...Array(pick([1, 1, 1, 2, 3])).fill("")); out.push(...block(d, typed)); } return out; }
const empty = (n: any) => n.type === "paragraph" && !n.content?.length;
function norm(n: any): any {
  if (!n.content) return n;
  const kids = n.content.map(norm), rest = kids.filter((k: any) => !empty(k));
  const opens = n.type === "list_item" && empty(kids[0]) && rest.length > 0;
  const out = { ...n, content: rest.length ? rest : kids.slice(0, 1) };
  if (n.type === "list_item" && (opens || rest.length < kids.length)) out.attrs = { ...n.attrs, spread: "?" };
  return out;
}
const loose = (a: any, b: any): boolean => { // two normed trees, where "?" stands for any spacing
  if (Array.isArray(a)) return Array.isArray(b) && a.length === b.length && a.every((x, i) => loose(x, b[i]));
  if (a && typeof a === "object") return !!b && typeof b === "object" && [...new Set([...Object.keys(a), ...Object.keys(b)])].every((k) => (k === "spread" && (a[k] === "?" || b[k] === "?")) || k === "blockId" || loose(a[k], b[k]));
  return a === b;
};
const lists = (n: any): number => (/_list$/.test(n.type) ? 1 : 0) + (n.content ?? []).reduce((c: number, k: any) => c + lists(k), 0);
const words = (n: any): string => (n.text ?? "") + (n.content ?? []).map(words).join(" ");
const c: Record<string, number> = {}, best: Record<string, [string, string, string]> = {};
for (let i = 0; i < Number(count); i++) {
  notes = 0; const t = blocks(3, false, 3).join("\n"); let d: any; try { d = E[0].parseMarkdown(t); } catch { continue; }
  const held = norm(d.toJSON()); const say = E.map((e) => { const w = e.serializeMarkdown(d); let back: any; try { back = e.parseMarkdown(w).toJSON(); } catch { return ["REFUSED", w]; } const r = norm(back);
    const exact = JSON.stringify(back) === JSON.stringify(d.toJSON());
    return [exact ? "RIGHT" : loose(held, r) ? "allowed" : lists(held) !== lists(r) ? "LISTS" : words(held).replace(/\s+/g, "") !== words(r).replace(/\s+/g, "") ? "WORDS" : JSON.stringify(held).replaceAll(/"spread":[^,}]+/g, "") === JSON.stringify(r).replaceAll(/"spread":[^,}]+/g, "") ? "spacing" : "place", w]; });
  const k = say.map((x) => x[0]).join(" -> ") + (say[0][0] === "RIGHT" && say[0][1] !== say[1][1] ? " BYTES CHANGED" : "");
  c[k] = (c[k] ?? 0) + 1; if (!best[k] || t.length < best[k][0].length) best[k] = [t, say[0][1], say[1][1]];
}
for (const [k, n] of Object.entries(c).sort((a, b) => b[1] - a[1])) { console.log(String(n).padStart(6), k); if (k !== "RIGHT -> RIGHT" && !/-> allowed$/.test(k)) console.log("        ", best[k].map((x) => JSON.stringify(x)).join("\n         ")); }
process.exit(0);
