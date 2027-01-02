export {};
const P = `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
const tally: Record<string, [number, number]> = {};
for (const line of (await Bun.file(`${import.meta.dir}/go.jsonl`).text()).split("\n")) {
  if (!line) continue;
  const go = JSON.parse(line);
  if (go.source !== "sent" || !go.written || go.written.refused) continue;
  const big = /^\d+-\d/.test(go.name);
  if (big !== (process.argv[2] === "big")) continue;
  if (big && +go.name.split("-")[1] >= 10) continue;
  const G = go.written.markdown;
  const [r] = text.readPieces([{ markdown: G, place: "whole", source: "stored", writeBack: true }]);
  const out = r.written?.markdown ?? `refused ${r.refused?.reason}`;
  const key = big ? go.name.split("-")[0] : go.name.split(" ")[0].replace(/^(?!start|end|item|heading|cell).*/, "middle");
  const t = (tally[key] ??= [0, 0]); t[0]++;
  if (out === G) { t[1]++; continue; }
  if (big) { let at = 0; while (out[at] === G[at]) at++; console.log(go.name, Buffer.byteLength(G), JSON.stringify(G.slice(at - 12, at + 12)), "->", JSON.stringify(out.slice(at - 12, at + 14))); }
  else console.log(JSON.stringify(go.name), "go", JSON.stringify(G), "ts", JSON.stringify(out), r.written?.same);
}
console.log(JSON.stringify(tally));
