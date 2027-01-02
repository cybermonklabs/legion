export {};
const P = `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
const inner = ["> b","```\n$d\n$```","***","| a |\n$| --- |","[^b]: c","[^b]:\n$    c\n\n$    d","1. > b","- > b","3. x","-","# h","<!-- c -->", ":::callout{#c1 kind=\"note\" title=\"b\"}\n$a\n$:::"];
const wraps: [string,string][] = [["- ","  "],["- a\n- ","  "],["- a\n  - ","    "],["> - a\n>   1. ",">      "],["- | t |\n  | - |\n  - ","    "],["1. a\n\n2. ","   "],["- a\n\n  - ","    "], ["- [ ] ","  "]];
for (const [w, pad] of wraps) for (const i of inner) for (const end of ["", `\n\n${pad}z`]) {
  const markdown = `${w}${i.replaceAll("$", pad)}${end}\n`;
  const [read] = text.readPieces([{ markdown, place: "whole", source: "stored", writeBack: true }]);
  if (read.written === undefined) { console.log("--", JSON.stringify(markdown), read.kind, read.refused?.reason ?? ""); continue; }
  const { same, markdown: out, misread, unreadable, reason } = read.written;
  if (!same || out !== markdown) console.log(same, JSON.stringify(markdown), out === markdown ? "=" : JSON.stringify(out), misread ?? unreadable ?? reason ?? "");
}
