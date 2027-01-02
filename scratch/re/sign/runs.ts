export {};
const P = `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
const t = (text: string, ...marks: string[]) => ({ type: "text", text, marks: marks.map((type) => ({ type })) });
const br = (isInline: boolean) => ({ type: "hardbreak", attrs: { isInline } });
const p = (...content: any[]) => ({ type: "paragraph", content });
const cell = (...content: any[]) => ({ type: "table", content: [{ type: "table_header_row", content: [{ type: "table_header", content: [p(t("h"))] }] }, { type: "table_row", content: [{ type: "table_cell", content: [p(...content)] }] }] });
const { schema } = text.editor;
for (const block of [p(t("first"), br(false)), p(t("first"), br(false), br(false)), p(t("a"), br(true), t("b")), { type: "heading", attrs: { level: 2 }, content: [t("h"), br(false)] }, p(t("alpha ")), p(t(" alpha")), cell(t("alpha ")), cell(t(" \u{1f389}")), cell(t("a", "strong"), t(" ")), cell(t("a"), br(false)), cell(t("a"), br(false), t("b")), p(t("a\nb")), p(t("a\u0000b")), p(t("a "), br(false), t(" b")), p(br(false)), p(br(true)), p(t("a"), br(false), t(" ")), p(t("alpha "), t("w2 ", "strong"), t(" gamma"))]) {
  const node = schema.nodeFromJSON(block);
  const [w] = text.writeRuns([{ blocks: [node], place: "whole" }]);
  console.log(JSON.stringify(block.type === "table" ? block.content?.[1] : block.content).slice(0, 130), "->", JSON.stringify(w.markdown ?? w), w.same, w.misread ?? w.unreadable ?? "");
}
