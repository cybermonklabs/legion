export {};
const P = process.env.PKGS ?? `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${process.env.TMPDIR}/re/w/packages/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
const t = (text: string) => ({ type: "text", text });
const p = (s: string) => ({ type: "paragraph", content: [t(s)] });
const li = (spread: boolean, ...content: any[]) => ({ type: "list_item", attrs: { spread }, content });
const ul = (...content: any[]) => ({ type: "bullet_list", attrs: { spread: false }, content });
for (const s of [false, true]) for (const block of [ul(li(s, p("beta"), ul(li(false, p("alpha"))), p("| x | w |"))), ul(li(s, p("beta"), ul(li(false, p("alpha"))), { type: "heading", attrs: { level: 2 }, content: [t("h")] })), ul(li(s, p("beta"), { type: "blockquote", content: [p("q")] }, p("after"))), ul(li(s, p("beta"), p("two")))]) {
  const node = text.editor.schema.nodeFromJSON(block);
  const [w] = text.writeRuns([{ blocks: [node], place: "whole" }]);
  console.log(s, JSON.stringify(w.markdown ?? w), w.same, w.misread ?? w.unreadable ?? "");
}
