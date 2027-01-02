export {};
const P = process.env.PKGS ?? `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
const texts: string[] = process.argv.slice(2).map((a) => JSON.parse(`"${a.replaceAll('"', '\\"')}"`));
for (const markdown of texts) for (const source of ["sent", "stored"]) {
  try {
    const [r] = text.readPieces([{ markdown, place: "whole", source, writeBack: true }]);
    console.log(source, JSON.stringify(markdown), r.kind, r.refused ? JSON.stringify(r.refused).slice(0, 300) : "", "\n  blocks", r.blocks.map(String).join(" ; ").slice(0, 300), "starts", JSON.stringify(r.starts), "\n  source", r.source.map((s: any) => `${s.path} ${s.type} ${s.from}-${s.to}`).join(", ").slice(0, 500), "\n  broken", JSON.stringify(r.broken), r.written ? JSON.stringify(r.written).slice(0, 200) : "");
  } catch (e) { console.log(source, JSON.stringify(markdown), "THROWS", e); }
}
