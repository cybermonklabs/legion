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
  const start = source.indexOf("const writesNothing");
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
  for (const md of JSON.parse(readFileSync(process.env.ROWS as string, "utf8"))) { current = md; try { engine.parseMarkdown(md); } catch {} }
  for (const f of (process.env.IN ?? "").split(",")) for (const l of readFileSync(f, "utf8").split("\n")) {
    if (!l) continue;
    const r = JSON.parse(l); if (ok.size > 0 && !ok.has(r.md)) continue;
    current = r.md; try { engine.parseMarkdown(r.md); } catch {}
  }
  const uniq = new Map<string, string>(); const own = new Set<string>(JSON.parse(readFileSync(process.env.ROWS as string, "utf8")));
  for (const [md, json] of held) { const k = uniq.get(json); if (k === undefined || (!own.has(k) && (own.has(md) || md.length < k.length))) uniq.set(json, md); }
  const cases = [...uniq].map(([json, md]) => ({ json, md, want: "" }));
  const run = (settle: any, c: { json: string }): string => { const n = JSON.parse(c.json); try { settle(n, parse); } catch (e) { return `throws`; } return spreads(n); };
  for (const c of cases) c.want = run(settleReal, c);
  cases.sort((a, b) => a.md.length - b.md.length);
  console.log("cases", cases.length);
  const shared = new Set<string>(JSON.parse(readFileSync(process.env.ROWS as string, "utf8")));
  const inRows = cases.filter((c) => shared.has(c.md));
  const others = cases.filter((c) => !shared.has(c.md));
  console.log("in the shared rows", inRows.length);
  const survivors: string[] = [], needed: { m: string; md: string }[] = [];
  const order = [...others];
  let n = 0, caught = 0;
  for (const m of mutants()) {
    const f = `${import.meta.dir}/m${++n}.ts`; writeFileSync(f, m.text);
    let settle: any; try { settle = (await import(f)).settleItemSpacing; } catch { continue; }
    const differs = (c: { json: string; want: string }) => run(settle, c) !== c.want;
    if (inRows.some(differs)) { caught += 1; continue; }
    const name = `${m.at}: ${source.split("\n")[m.at - 1]?.trim()} | ${m.from.trim()} -> ${m.to.trim()}`;
    const by = order.find(differs);
    if (by === undefined) survivors.push(name); else { needed.push({ m: name, md: by.md }); console.log(name, JSON.stringify(by.md)); }
    writeFileSync(process.env.OUT as string, JSON.stringify({ mutants: n, caught, survivors, needed }, null, 1));
  }
  writeFileSync(process.env.OUT as string, JSON.stringify({ mutants: n, caught, survivors, needed }, null, 1));
  console.log("mutants", n, "caught by the rows", caught, "need a text", needed.length, "survive", survivors.length);
}, 3_000_000);
