const Q = process.env.PKGS ?? `${process.env.TMPDIR}/re/w/packages`; const P = `${Q}/proof-editor`;
const { createServerText } = await import(`${P}/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${Q}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
for (const m of ["| one\\ |\n| - |\n", "| one\\ | b |\n| - | - |\n| c\\\\ | d\\ |\n", "a\\\n", "[p](<https://x.test/a(b)>)\n", "![p](<https://x.test/a(b)> \"t\")\n"]) {
  const [r] = text.readPieces([{ markdown: m, place: "whole", source: "stored", writeBack: true }]);
  console.log(JSON.stringify(r.written?.markdown ?? r.refused), r.written?.same);
}
export {};
const colons = Array.from({ length: 33 }, (_, depth) => ":".repeat(35 - depth));
const nested = [...colons.map((fence) => `${fence}callout{kind="note"}`), "x"];
const md = `a\n\n${[...nested, ...colons.slice().reverse()].join("\n")}\n`;
for (const source of ["sent", "stored"]) { const [r] = text.readPieces([{ markdown: md, place: "whole", source }]); console.log(r.refused, r.blocks.length); }
for (const m of ['a_b [c](<https://x.test/d_(e)> "f") ![g](<h(i).png>)\n', "[a](<b)>) a_b\n", "| [a](<b(|)>) |\n| - |\n", "<https://x.test/a(b)> x\n", "[https://x.test/(b)](https://x.test/(b)) x\n"]) {
  const [r] = text.readPieces([{ markdown: m, place: "whole", source: "stored", writeBack: true }]);
  console.log(JSON.stringify(r.written?.markdown ?? r.refused), r.written?.same);
}
