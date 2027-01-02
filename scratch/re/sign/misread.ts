export {};
const T = `${process.env.TMPDIR}/re`, P = process.env.PKGS ?? `${T}/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${T}/w/packages/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
const given = new Map((await Bun.file(`${T}/dump/given.json`).json()).map((g: any) => [g.name, g.markdown]));
let same = 0;
for (const name of await Bun.file(`${T}/sign/misread.json`).json()) {
  const [r] = text.readPieces([{ markdown: given.get(name) as string, place: "whole", source: "stored", writeBack: true }]);
  if (r.written?.same) { same++; continue; }
  console.log(name, r.written?.misread ?? r.written?.unreadable ?? r.written?.reason ?? JSON.stringify(r.refused)?.slice(0, 100));
}
console.log("same", same);
