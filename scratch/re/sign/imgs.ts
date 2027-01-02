export {};
const P = process.env.PKGS ?? `${process.env.TMPDIR}/re/w/packages`;
const { engineReader } = await import(`${P}/proof-editor/src/engine-reader.ts`);
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
const t = (name: string, f: () => unknown) => { const s = performance.now(); const r = f(); console.log("IMGS", name, Math.round(performance.now() - s), "ms", r); };
const images = (d: number) => `${"![".repeat(d)}a${"](u)".repeat(d)}\n`;
engineReader.parse(images(5)); text.readPieces([{ markdown: images(5), place: "whole", source: "sent" }]);
for (const d of [25, 50, 100]) { t(`parse ${d}`, () => void engineReader.parse(images(d))); t(`read ${d}`, () => text.readPieces([{ markdown: images(d), place: "whole", source: "sent" }])[0].kind); }
t("read 101", () => text.readPieces([{ markdown: images(101), place: "whole", source: "sent" }])[0].kind);
t("read 100 x 5", () => text.readPieces([{ markdown: `${images(100)}\n`.repeat(5), place: "whole", source: "sent" }])[0].kind);
