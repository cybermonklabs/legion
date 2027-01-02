const P = process.env.PKGS as string;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const schema = await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json();
const text = await createServerText(schema);
const files = (await new Response(Bun.spawn(["git", "ls-files", "*.md"], { cwd: `${P}/..` }).stdout).text()).trim().split("\n");
const kinds = new Map<string, string[]>();
const note = (kind: string, line: string) => kinds.set(kind, [...(kinds.get(kind) ?? []), line]);
let refused = 0; let taken = 0; let differ = 0; let spent = 0;
for (const file of files) {
  const markdown = await Bun.file(`${P}/../${file}`).text();
  const began = performance.now();
  const [r] = text.readPieces([{ markdown, place: "whole", source: "stored", writeBack: true }]);
  spent += performance.now() - began;
  if (r.kind !== "answered") { refused++; note(`refused: ${r.refused?.reason.slice(0, 60)}`, file); continue; }
  const written = r.written;
  if (written === undefined || written.kind !== "written") { note("not written", file); continue; }
  taken++;
  if (!written.same) { differ++; note("reads otherwise", `${file}: ${(written as any).misread}`); }
  const before = new Set(markdown.split("\n").map((l) => l.trim()));
  const flat = markdown.replace(/\s+/g, " ");
  for (const line of written.markdown.split("\n")) {
    if (before.has(line.trim())) continue;
    for (const [, found] of line.matchAll(/(\S{0,18}(?:\\[!-/:-@[-`{-~]|<https?:|&#)\S{0,18})/g)) if (!flat.includes(found)) note(`added ${/\\.|<http|&#/.exec(found)?.[0]}`, found);
  }
}
console.log(`REAL ${files.length} files, ${taken} written, ${refused} refused, ${differ} read otherwise, ${Math.round(spent)} ms`);
for (const [kind, lines] of kinds) console.log(kind, lines.length, JSON.stringify(lines.slice(0, 12)));
