export {};
const P = `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
const given = (await Bun.file(`${import.meta.dir}/given.json`).json()).filter((g: any) => /^\d/.test(g.name));
const seen: Record<string, [number, number, number]> = {};
for (const { name, markdown } of given) {
  if (+name.split("-")[1] >= 12) continue;
  const asGo = markdown.replace(/ _([a-z])/g, " \\_$1").replace(/2\*3/g, "2\\*3");
  const [r] = text.readPieces([{ markdown: asGo, place: "whole", source: "sent", writeBack: true }]);
  const all = (seen[name.split("-")[0]] ??= [0, 0, 0]);
  const out = r.written.markdown; all[0]++;
  if (out === asGo) all[1]++;
  else { let at = 0; while (out[at] === asGo[at]) at++; console.log(name, asGo.length, JSON.stringify(asGo.slice(at - 12, at + 12)), "->", JSON.stringify(out.slice(at - 12, at + 14))); }
}
console.log(seen);
