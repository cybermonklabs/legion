export {};
const P = `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
const c = ':::callout{#c1 kind="note" title="T"}';
for (const [markdown, place] of [[`a\r\n\r\n${c}\r\nhi\r\n:::\r\n\r\nlast\r\n`, "whole"], [`${c}\nhi\n:::\n`, "whole"], [`${c}\nhi\n`, "inside"], [`${c}\n- hi\n`, "inside"], [`${c}\n> hi\n`, "inside"], [`> ${c}\n> hi\n`, "inside"], [":::requirement\nOld.\n:::\n","whole"]] as const) {
  const [read] = text.readPieces([{ markdown, place, source: "stored" }]);
  console.log(JSON.stringify(markdown), read.kind, read.refused?.reason ?? "", JSON.stringify(read.refused?.block ?? null), read.blocks.map(String).join("; "), read.starts.join());
}
