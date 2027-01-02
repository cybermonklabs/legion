// many.ts <schema packages> <seed|file.json> <count> <editor src dir>...: one text, one parse, a writer per src; the first src is the reference
import { readFileSync } from "node:fs";
const [S, seedArg, countArg, ...srcs] = process.argv.slice(2); const fromFile = /\.json$/.test(seedArg); const seed = Number(seedArg);
const blockSchema = JSON.parse(readFileSync(`${S}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const E = await Promise.all(srcs.map(async (d) => (await import(d.endsWith('.ts') ? d : `${d}/lib-headless.ts`)).createHeadlessProof({ blockSchema, blockId: () => "b-1" })));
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

const J = (d: any) => JSON.stringify(d.toJSON());
const texts: string[] = fromFile ? JSON.parse(readFileSync(seedArg, "utf8")) : Array.from({ length: Number(countArg) }, () => { notes = 0; return blocks(4, false, 3).join("\n"); });
const shape = (n: any): string => n.type === "text" ? JSON.stringify(n.text) : n.type.replace("bullet_list", "ul").replace("ordered_list", "ol").replace("list_item", "li").replace("paragraph", "p").replace("blockquote", "q").replace("footnote_definition", "fn") + (n.attrs?.spread !== undefined ? (String(n.attrs.spread) === "true" ? "+" : "-") : "") + (n.content ? "(" + n.content.map(shape).join(" ") + ")" : "");
const c: Record<string, Record<string, number>> = {}; const best: Record<string, any> = {};
for (const t of texts) {
  let d: any; try { d = E[0].parseMarkdown(t); } catch { continue; }
  const want = J(d); const seen = new Map<string, boolean>();
  const reads = (w: string) => { if (!seen.has(w)) { let ok = false; try { ok = J(E[0].parseMarkdown(w)) === want; } catch {} seen.set(w, ok); } return seen.get(w)!; };
  const r = E.map((e: any) => { const w = e.serializeMarkdown(d); return [w, reads(w)] as const; });
  for (let i = 1; i < r.length; i++) {
    if (process.env.WRONG && !r[i][1]) { let back = "unread"; try { back = shape(E[0].parseMarkdown(r[i][0]).toJSON()); } catch {} console.log("WRONG " + JSON.stringify([t, r[i][0], shape(d.toJSON()), back])); }
    if (process.env.KEEP && r[0][1] && r[0][0] !== r[i][0]) console.log("KEEP " + JSON.stringify(t));
    const k = `${r[0][1] ? "right" : "wrong"} -> ${r[i][1] ? "right" : "wrong"}${r[0][0] === r[i][0] ? "" : ", bytes changed"}`; const n = srcs[i].split("/").pop()!.replace(/^lib-headless--/, "src-");
    (c[n] ??= {})[k] = (c[n][k] ?? 0) + 1;
    if (r[0][0] !== r[i][0]) { const at = `${n} | ${k}${process.env.BEFORE && r[1][0] === r[0][0] && r[0][1] ? " (right before too)" : ""}`; if (!best[at] || best[at].t.length > t.length) best[at] = { t, ref: r[0][0], got: r[i][0] }; }
  }
}
for (const [n, x] of Object.entries(c)) console.log(n, JSON.stringify(x));
if (!process.env.QUIET) for (const [k, x] of Object.entries(best).sort()) console.log("\n##", k, "\n", JSON.stringify(x.t), "\n ref", JSON.stringify(x.ref), "\n got", JSON.stringify(x.got));
process.exit(0);
