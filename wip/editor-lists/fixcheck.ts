// bun fixcheck.ts <packages> <before.json> <after.json>: of each fixture whose text changed, whether the old and the new text read back as the document
const [pk, a, b] = process.argv.slice(2);
const { createHeadlessProof } = await import(`${pk}/proof-editor/src/lib-headless.ts`);
const { serverBlockSchema } = await import(`${pk}/proof-editor/tests/block-schema-fixture.ts`);
const e = await createHeadlessProof({ blockSchema: serverBlockSchema, blockId: () => "b-1" });
const n = (d: unknown) => JSON.stringify(d, (k, v) => (k === "blockId" ? undefined : v));
const J = async (f: string) => { const j = await Bun.file(f).json(); return Array.isArray(j) ? j : (j.fixtures ?? j.documents ?? Object.values(j)[0]); };
const A = await J(a), B = await J(b);
const out: Record<string, number> = {};
for (let i = 0; i < A.length; i++) {
  const x = A[i].rendered_by_milkdown, y = B[i].rendered_by_milkdown;
  if (x === y) continue;
  const first = n(e.parseMarkdown(A[i].markdown ?? A[i].md ?? x).toJSON());
  const ox = n(e.parseMarkdown(x).toJSON()) === first, oy = n(e.parseMarkdown(y).toJSON()) === first;
  const k = `${ox ? "right" : "wrong"} -> ${oy ? "right" : "wrong"}`;
  out[k] = (out[k] ?? 0) + 1;
  console.log(k, A[i].name ?? i, Object.keys(A[i]).join(","));
  if (ox || !oy) { const xs = x.split("\n"), ys = y.split("\n"); let p = 0; while (xs[p] === ys[p]) p++; console.log("  old", JSON.stringify(xs.slice(Math.max(0, p - 4), p + 6).join("\n"))); console.log("  new", JSON.stringify(ys.slice(Math.max(0, p - 4), p + 6).join("\n"))); }
}
console.log(out);
