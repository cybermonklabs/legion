// CHECKOUT=<checkout> IN=<texts.jsonl,...> OUT=<json> bun test mut/mut.test.ts : which conditions of item-spacing.ts a text can tell apart
import { mock, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
const E = `${process.env.CHECKOUT}/packages/proof-editor`;
const S = `${E}/src/item-spacing.ts`;
const source = readFileSync(S, "utf8");
const real = await import(S);
const settleReal = real.settleItemSpacing;
let current = "";
let parse: any;
const held: [string, string][] = [];
const bare = (_k: string, v: unknown) => (_k === "position" ? undefined : v);
mock.module(S, () => ({ settleItemSpacing: (node: any, p: any) => { parse = p; held.push([current, JSON.stringify(node, bare)]); settleReal(node, p); } }));
const { createHeadlessProof } = await import(`${E}/src/lib-headless.ts`);
const blockSchema = JSON.parse(readFileSync(`${process.env.CHECKOUT}/packages/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const spreads = (n: any, o: string[] = []): string => { if (n.type === "list" || n.type === "listItem") o.push(n.spread ? "+" : "-"); for (const c of n.children ?? []) spreads(c, o); return o.join(""); };
function mutants(): { at: number; from: string; to: string; text: string }[] {
  const out: { at: number; from: string; to: string; text: string }[] = [];
  const start = source.indexOf("function holdsBreak");
  const ops: [RegExp, string | ((m: RegExpExecArray) => string)][] = [
    [/ && /g, " || "], [/ \|\| /g, " && "], [/ === /g, " !== "], [/ !== /g, " === "], [/ > 0/g, " >= 0"], [/ > 1/g, " > 0"], [/ <= 2/g, " <= 1"],
    [/\b(blanks: |\? |: |blanks = |, )([0-3])\b/g, (m) => m[1] + (m[2] === "0" ? "1" : m[2] === "1" ? "0" : String(+m[2] - 1))],
    [/return true;/g, "return false;"], [/return false;/g, "return true;"], [/return undefined;/g, "return undefined as never, block as never;"],
    [/!(?=[a-z])/g, ""], [/, true\)/g, ", false)"], [/, false\)/g, ", true)"], [/exact: true/g, "exact: false"], [/exact: false/g, "exact: true"],
    [/\.slice\(0, -1\)/g, ""], [/ - own/g, ""], [/: " "\}/g, ": `\\n${indent}`}"], [/`>\\n\$\{indent\}`/g, '""'],
  ];
  for (const [re, to] of ops) for (const m of source.matchAll(re)) {
    if (m.index < start || to === "return undefined as never, block as never;") continue;
    const t = typeof to === "string" ? to : to(m as RegExpExecArray);
    out.push({ at: source.slice(0, m.index).split("\n").length, from: m[0], to: t, text: source.slice(0, m.index) + t + source.slice(m.index + m[0].length) });
  }
  return out.sort((a, b) => a.at - b.at);
}
test("mutants", async () => {
  const engine = await createHeadlessProof({ blockSchema, blockId: () => "b-000001" });
  const ok = new Set((process.env.SAME ?? "").split(",").filter(Boolean).flatMap((f) => JSON.parse(readFileSync(f, "utf8"))));
  for (const f of (process.env.IN ?? "").split(",")) for (const l of readFileSync(f, "utf8").split("\n")) {
    if (!l) continue;
    const r = JSON.parse(l); if (ok.size > 0 && !ok.has(r.md)) continue;
    current = r.md; try { engine.parseMarkdown(r.md); } catch {}
  }
  const uniq = new Map<string, string>();
  for (const [md, json] of held) { const k = uniq.get(json); if (k === undefined || md.length < k.length) uniq.set(json, md); }
  const cases = [...uniq].map(([json, md]) => ({ json, md, want: "" }));
  const run = (settle: any, c: { json: string }): string => { const n = JSON.parse(c.json); try { settle(n, parse); } catch (e) { return `throws`; } return spreads(n); };
  for (const c of cases) c.want = run(settleReal, c);
  cases.sort((a, b) => a.md.length - b.md.length);
  console.log("cases", cases.length);
  const report: unknown[] = []; const kills: { m: string; by: string[] }[] = [];
  let n = 0;
  for (const m of mutants()) {
    const f = `${import.meta.dir}/m${++n}.ts`; writeFileSync(f, m.text);
    let settle: any; try { settle = (await import(f)).settleItemSpacing; } catch { continue; }
    const by: string[] = [];
    for (const c of cases) if (run(settle, c) !== c.want) { by.push(c.md); if (by.length >= 400) break; }
    const name = `${m.at}: ${source.split("\n")[m.at - 1]?.trim()} | ${m.from.trim()} -> ${m.to.trim()}`;
    kills.push({ m: name, by }); if (by.length === 0) report.push(name);
  }
  const chosen: string[] = []; let left = kills.filter((k) => k.by.length > 0);
  while (left.length > 0) {
    const score = new Map<string, number>(); for (const k of left) for (const t of k.by) score.set(t, (score.get(t) ?? 0) + 1);
    const best = [...score].sort((a, b) => b[1] - a[1] || a[0].length - b[0].length)[0][0];
    chosen.push(best); left = left.filter((k) => !k.by.includes(best));
  }
  writeFileSync(process.env.OUT as string, JSON.stringify({ mutants: kills.length, survivors: report, chosen }, null, 1));
  console.log("mutants", kills.length, "survive", report.length, "chosen", chosen.length);
}, 3_000_000);
