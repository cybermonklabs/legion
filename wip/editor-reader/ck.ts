import { readFileSync } from "node:fs";
const { createHeadlessProof } = await import(`${process.argv[2]}/packages/proof-editor/src/lib-headless.ts`);
const { serverBlockSchema } = await import(`${process.argv[2]}/packages/proof-editor/tests/block-schema-fixture.ts`);
const e = await createHeadlessProof({ blockSchema: serverBlockSchema });
const strip = (n: any): any => ({ ...n, attrs: n.attrs && Object.fromEntries(Object.entries(n.attrs).filter(([k]) => !/blockId|block_id/i.test(k))), content: n.content?.map(strip) });
for (const l of readFileSync(process.argv[3], "utf8").trim().split("\n")) {
  const { md } = JSON.parse(l); const a = e.parseMarkdown(md); const w = e.serializeMarkdown(a); const b = e.parseMarkdown(w);
  console.log(JSON.stringify(strip(a.toJSON())) === JSON.stringify(strip(b.toJSON())) ? "kept" : "LOST", JSON.stringify(md), "->", JSON.stringify(w));
}
