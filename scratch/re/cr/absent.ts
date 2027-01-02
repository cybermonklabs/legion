export {};
const P = process.env.PKGS ?? `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
const { schema } = text.editor;
const typed = ':::callout{#c1 kind="note" title="T"}\n';
const given = process.argv[2] ? (await Bun.file(process.argv[2]).json()).texts.map((t: any) => t.markdown) : ["```\nx\n```\n", "```go a=b\nx\n```\n", "![](/a)\n", "![b](/a)\n", "![b](/a \"t\")\n", "[b](/a)\n", "[b](/a \"t\")\n", "<https://a.test>\n", "- a\n- b\n", "- a\n\n  b\n", "1. a\n", "4. a\n", "- [ ] a\n- [x] b\n", "| a | b |\n| - | :-: |\n| c | d |\n", "[^a]: b\n\nc[^a]\n", "# a\n", "***\n", "a<br>b\n", "a\nb\\\nc\n", `${typed}a\n:::\n`, "`a` **b** *c* ~~d~~\n"];
let n = 0; const seen = new Map<string, [number, string]>();
for (const markdown of given) {
  const [r] = text.readPieces([{ markdown, place: "whole", source: "stored" }]);
  if (r.kind !== "answered") continue;
  const change = (v: any): any => ({ ...v, ...(v.attrs && { attrs: Object.fromEntries(Object.entries(v.attrs).filter(([, x]) => x !== null)) }), ...(v.marks && { marks: v.marks.map(change) }), ...(v.content && { content: v.content.map(change) }) });
  const write = (blocks: any[]) => text.writeRuns([{ blocks, place: "whole" }])[0] as any;
  const own = write([...r.blocks]); const other = write(r.blocks.map((b: any) => schema.nodeFromJSON(change(b.toJSON()))));
  n++;
  const a = `${own.same} ${own.misread ?? own.unreadable ?? own.reason ?? ""}`, b = `${other.same} ${other.misread ?? other.unreadable ?? other.reason ?? ""}`;
  if (a !== b || own.markdown !== other.markdown) { const key = `${a} => ${b}${own.markdown === other.markdown ? "" : " TEXT"}`.slice(0, 200); const [c, e] = seen.get(key) ?? [0, JSON.stringify(markdown).slice(0, 120)]; seen.set(key, [c + 1, e]); }
}
console.log(n, "texts"); for (const [k, [c, e]] of [...seen].slice(0, 60)) console.log(c, k, e);
