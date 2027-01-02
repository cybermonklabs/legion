export {};
const T = `${process.env.TMPDIR}/re`, P = `${T}/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
for (const markdown of Object.values(await Bun.file(`${T}/sign/foot.json`).json()) as string[]) {
  const [r] = text.readPieces([{ markdown, place: "whole", source: "stored", writeBack: true }]);
  console.log(r.blocks.map(String).join("\n"), "\n", JSON.stringify(r.written?.markdown), r.written?.same, r.written?.misread);
}
