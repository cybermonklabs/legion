const P = `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
for (const m of process.argv.slice(2)) { const [r] = text.readPieces([{ markdown: JSON.parse(`"${m}"`), place: "whole", source: "stored", writeBack: true }]); console.log(JSON.stringify(r.written?.markdown ?? r.refused), process.env.OFF ? r.written?.offsets.map((o: any) => `${o.id} ${o.type} ${o.from}-${o.to}`).join(", ") : ""); }
export {};
