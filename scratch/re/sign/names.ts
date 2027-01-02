export {};
const P = `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
const go = (await Bun.file(`${P}/../../dump/go.jsonl`).text()).split("\n").find((l) => l.includes('"corpus/footnote-label-escapes.md"') && l.includes('"stored"'));
const g = JSON.parse(go as string).written.markdown;
const [r] = text.readPieces([{ markdown: g, place: "whole", source: "stored", writeBack: true }]);
const t = r.written.markdown.split("\n"), G = g.split("\n");
console.log("same", r.written.same, "lines that differ", G.flatMap((l: string, i: number) => l === t[i] ? [] : [[l, t[i]]]).slice(0, 12));
const names = ["f&g", "a*", "a_b", "a~b", "a@b.c", "a<b", "a`b", "&copy;", "h\\]i", "h\\[i", "d\\e", "d\\\\e", "!a", "a|b", "www.x.y", "http://x.y", "$a", "a\\*b*"];
for (const name of names) for (const form of [`x [^${name}] y *z* \`c\`\n\n[^${name}]: k\n`, `| a [^${name.replaceAll("|", "\\|")}] |\n| - |\n\n[^${name}]: k\n`]) {
  const [w] = text.readPieces([{ markdown: form, place: "whole", source: "sent", writeBack: true }]);
  const out = w.written?.markdown;
  if (!w.written?.same || out !== form.replace("| - |", "| --- |")) console.log(JSON.stringify(form), JSON.stringify(out ?? w.refused), w.written?.same);
}
