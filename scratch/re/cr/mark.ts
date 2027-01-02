export {};
const P = `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
const typed = ':::callout{#c1 kind="note" title="T"}\n';
const M = "\ufeff";
const show = (s: string) => JSON.stringify(s).replaceAll(M, "<M>");
const wholes = [`${M}one\n`, `${M}${M}one\n`, `a\n\n${M}one\n`, `${M}one\n\n${M}two\n`, `# ${M}one\n`, `- ${M}one\n`, `> ${M}one\n`, `${typed}${M}one\n:::\n`, `${typed}a\n\n${M}one\n:::\n`, `a\n\n${typed}${M}one\n:::\n`, `a\n\n- b\n\n  ${M}one\n`, `| ${M}a |\n| --- |\n| ${M}b |\n`, `a\n\n${M}# b\n`, `&#xFEFF;one\n`];
for (const markdown of wholes) for (const source of ["sent", "stored"] as const) {
  const [r] = text.readPieces([{ markdown, place: "whole", source, writeBack: true }]);
  if (r.kind !== "answered" || r.written?.kind !== "written") { console.log(source, show(markdown), r.kind, JSON.stringify(r.refused ?? "")); continue; }
  const w = r.written; const notes: string[] = [];
  const bytes = Buffer.from(w.markdown);
  const inner = (blocks: readonly any[], starts: readonly number[] | undefined, where: string) => blocks.forEach((block, i) => {
    const place = where === "top" && i === 0 ? "opening" : "inside";
    const [alone] = text.writeRuns([{ blocks: [block], place, readBack: true }]);
    if (alone.kind !== "written") { notes.push(`${where}.${i} ${alone.reason}`); return; }
    if (starts) { const end = starts[i + 1] ?? bytes.length; const want = bytes.subarray(starts[i], end).toString().replace(/\n+$/, "\n"); if (want !== alone.markdown) notes.push(`${where}.${i} written ${show(alone.markdown)} and in the whole ${show(want)}`); }
    if (!alone.same) notes.push(`${where}.${i} alone not same: ${(alone as any).misread}`);
    const [back] = text.readPieces([{ markdown: alone.markdown, place, source }]);
    if (back.blocks.length !== 1 || back.blocks[0].textContent !== block.textContent) notes.push(`${where}.${i} read back ${show(back.blocks.map(String).join(";"))}`);
    if (block.type.name === "callout") inner(block.children, undefined, "typed");
  });
  inner(r.blocks, w.starts, "top");
  console.log(source, show(markdown), "->", show(w.markdown), w.same, show(r.blocks.map(String).join(";")).slice(0, 120), notes.join(" / "));
}
