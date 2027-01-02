// shrink.ts <try dir> <seeds per kind> <rounds>: shortens the texts of a try-branch.sh report, on its two sides
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { lines } from "./compare/packages/envoy/internal/dispatch/pmdoc/gen/lines.ts";
const [at, seeds, rounds] = [process.argv[2], Number(process.argv[3]), Number(process.argv[4])];
const only = process.argv[5];
const gen = join(import.meta.dir, "compare/packages/envoy/internal/dispatch/pmdoc/gen");
type Found = { state: string; kind: string; head: { md: string } };
const signed = (path: string) => {
  const found = new Map<string, string[]>();
  for (const line of lines(path)) {
    const { state, kind, head } = JSON.parse(line) as Found;
    found.set(head.md, [...(found.get(head.md) ?? []), `${state} ${kind}`]);
  }
  return new Map([...found].map(([md, kinds]) => [md, kinds.sort().join(", ")]));
};
const known = new Map<string, string>();
function probe(texts: string[]) {
  const todo = [...new Set(texts)].filter((md) => md !== "" && !known.has(md));
  for (let from = 0; from < todo.length; from += 1500) {
    const part = todo.slice(from, from + 1500);
    writeFileSync(join(at, "shrink.jsonl"), part.map((md, n) => `${JSON.stringify({ id: String(n), md })}\n`).join(""));
    const ran = Bun.spawnSync(["bash", join(gen, "differential.sh"), "--base-build", join(at, "base-build"), "--base-editor", join(at, "base-editor"),
      "--head-test", join(at, "head-build/pmdoc.test"), "--head-editor", join(at, "head-editor"), "--only-new-texts", "--corpus", join(at, "shrink.jsonl"), "--out", join(at, "shrink")],
      { env: { ...process.env, PMDOC_DIFF_SHARDS: "1" } });
    if (ran.exitCode > 1) throw new Error(ran.stderr.toString());
    const found = signed(join(at, "shrink/report.jsonl"));
    for (const md of part) known.set(md, found.get(md) ?? "");
  }
}
function* variants(md: string, size: number) {
  if (size > 0) {
    for (let from = 0; from < md.length; from += size) yield md.slice(0, from) + md.slice(from + size);
    return;
  }
  const rows = md.split("\n");
  for (let n = 0; n < rows.length; n++) {
    yield rows.toSpliced(n, 1).join("\n");
    yield rows.slice(0, n).join("\n");
    yield rows.slice(n).join("\n");
  }
}
const groups = new Map<string, string[]>();
for (const [md, signature] of signed(join(at, "out/report.jsonl"))) {
  if (only && !signature.includes(only)) continue;
  groups.set(signature, [...(groups.get(signature) ?? []), md]);
}
let state = [...groups].flatMap(([signature, texts]) =>
  texts.sort((a, b) => a.length - b.length).slice(0, seeds).map((md) => ({ signature, md })));
console.error(`${groups.size} signatures, ${state.length} texts`);
for (const size of [0, 0, 16, 8, 0, 4, 2, 1, 1, 1, 1].slice(0, rounds)) {
  probe(state.flatMap(({ md }) => [...variants(md, size)]));
  for (const row of state)
    for (const shorter of variants(row.md, size))
      if (shorter.length < row.md.length && known.get(shorter) === row.signature) row.md = shorter;
  state = [...new Map(state.map((row) => [`${row.signature} ${row.md}`, row])).values()];
}
state.sort((a, b) => a.md.length - b.md.length);
mkdirSync(at, { recursive: true });
writeFileSync(join(at, "short.jsonl"), state.map((row) => `${JSON.stringify(row)}\n`).join(""));
for (const { signature, md } of state) console.log(`${JSON.stringify(md)}\t${signature}`);
