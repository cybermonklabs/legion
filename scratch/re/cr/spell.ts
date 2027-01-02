export {};
const P = `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
const t = (text: string, ...marks: any[]) => ({ type: "text", text, marks: marks.map((m) => typeof m === "string" ? { type: m } : m) });
const link = (href: string) => ({ type: "link", attrs: { href } });
const br = (isInline: boolean) => ({ type: "hardbreak", attrs: { isInline } });
const html = (value: string) => ({ type: "html", attrs: { value } });
const p = (...content: any[]) => ({ type: "paragraph", content });
const li = (checked: any, ...content: any[]) => ({ type: "list_item", attrs: { checked, spread: true }, content });
const ul = (...content: any[]) => ({ type: "bullet_list", attrs: { spread: true }, content });
const { schema } = text.editor;
const all: Record<string, any[]> = {
  words: [p(t("snake_case a_b 1_2")), p(t("a", "strong"), t("(b)", "emphasis"), t("c")), p(t("a", "emphasis"), t("(b)", "strong"), t("c")), p(t("x"), t("(b)", "strike_through"), t("c")), p(t("x"), t("b.", "strike_through"), t("c")), p(t("a\nb", "inlineCode")), p(t("a@b_c.d", link("mailto:a@b_c.d"))), p(t("http://a\\", link("http://a\\")), t(" z")), p(t("a"), br(true), html("<b>"), t("x")), p(t("a"), br(false), html("<b>"), t("x")), p(t("a"), br(true)), p(t("a "), t(" b ", "strong"), t("c")), p(t(" b ", "strong"), t("c")), p(t("a "), t("b ", link("/u")), t("c")), p(t("a"), t(" b", "strike_through"), t("c"))],
  items: [ul(li(true, p(), p(t("two")))), ul(li(false, p(), p(t("two")), ul(li(null, p(t("x")))))), ul(li(true, p(), p())), ul(li(null, p(), p(t("two")))), ul(li(true, p(br(false)), p(t("two")))), ul(li(true, p())), ul(li(true, p(), ul(li(null, p(t("x")))))), ul(li(true, p(t("a"))), li(true, p(), p(t("two"))))],
};
for (const block of all[process.argv[2]]) {
  let node; try { node = schema.nodeFromJSON(block); } catch (e) { console.log(String(e)); continue; }
  const [w] = text.writeRuns([{ blocks: [node], place: "whole" }]);
  console.log(String(node).slice(0, 110), "->", JSON.stringify(w.markdown ?? w).slice(0, 200), w.same, JSON.stringify(w.misread ?? w.unreadable ?? "").slice(0, 200));
}
