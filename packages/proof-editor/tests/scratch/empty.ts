const P = process.env.PKGS ?? `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
const all = ["", "  - \tx", "- # a\n- \n", "- ***\n", "1. - x\n", "> - ```\n>   x\n>   ```\n", "- - # a\n", "> \n", ":::ask{#a1 multiple=\"false\" state=\"open\" urgency=\"med\"}\n- x\n:::\n", "- :::callout{#c1 kind=\"note\" title=\"T\"}\n  :::\n- a\n\n  :::callout{#c2 kind=\"note\" title=\"T\"}\n  :::\n", "> # a\n", "[^a]: # b\n\nx[^a]\n", "- > x\n", "- | a |\n  | - |\n", ":::callout{#c1 kind=\"note\"}\n:::\n", "- [ ] # a\n", "- \n\n  # b\n"];
for (const m of all) {
  const [r] = text.readPieces([{ markdown: m, place: "whole", source: "stored", writeBack: true }]);
  if (!r.written) { console.log(JSON.stringify(m), "no written", r.refused); continue; }
  const w = r.written.markdown;
  const wrote = r.written.offsets.filter((o: any) => o.type === "paragraph" && o.from === o.to).map((o: any) => `${o.id} ${o.from}`);
  const [again] = text.readPieces([{ markdown: w, place: "whole", source: "stored" }]);
  const read = again.source.filter((o: any) => o.type === "paragraph" && o.from === o.to).map((o: any) => `/${o.path} ${Math.max(o.from, 0)}`);
  const sorted = r.written.offsets.every((o: any, i: number, l: any[]) => i === 0 || l[i - 1].from <= o.from);
  console.log(wrote.join() === read.join() ? "ok " : "BAD", sorted, JSON.stringify(w), "wrote", wrote.join("; "), "read", read.join("; "));
}
export {};
