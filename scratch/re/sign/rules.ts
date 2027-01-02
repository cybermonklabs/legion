export {};
const P = process.env.PKGS ?? `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
for (const spread of [false, true]) for (const block of await Bun.file(process.env.RULES ?? `${process.env.TMPDIR}/re/sign/rules.json`).json()) {
  const given = JSON.parse(JSON.stringify(block), (_k, v) => v?.type === "list_item" ? { ...v, attrs: { spread, ...v.attrs } } : v);
  const node = text.editor.schema.nodeFromJSON(given);
  const [w] = text.writeRuns([{ blocks: [node], place: "whole", readBack: true }]);
  console.log(spread, JSON.stringify(w.markdown ?? w), w.same, w.misread ?? w.unreadable ?? "", "=>", w.read?.map(String).join(" "));
}
