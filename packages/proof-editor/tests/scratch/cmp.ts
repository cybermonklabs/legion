export {};
const T = process.env.CMP ?? `${process.env.TMPDIR}/re`;
const P = process.env.PKGS ?? `${T}/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
const given = new Map((await Bun.file(`${T}/${process.env.GIVEN ?? "dump"}/given.json`).json()).map((g: any) => [g.name, g.markdown]));
const only = process.argv[2] ? new RegExp(process.argv[2]) : undefined;
const [part, parts] = (process.env.PART ?? "0/1").split("/").map(Number);
const causes = new Map<string, { n: number; texts: string[] }>();
const shown = +(process.env.SHOW ?? 3);
const note = (cause: string, line: string, size: number) => {
  const c = causes.get(cause) ?? { n: 0, texts: [] };
  c.n++; c.texts.push(`${String(size).padStart(6)} ${line}`); causes.set(cause, c);
};
const strip = (s: string) => s.replace(/^outside Proof schema: /, "");
const normal = (s: string) => strip(s).replace(/\d+/g, "N").replace(/"(?:[^"\\]|\\.)*"/g, '""').slice(0, 90);
let index = 0, compared = 0;
const typesOf = (b: any): string => `${b.type}${b.content && b.content.some((c: any) => c.type !== "text") ? `(${b.content.map(typesOf).join()})` : ""}`;
for (const line of (await Bun.file(`${T}/${process.env.GIVEN ?? "dump"}/go.jsonl`).text()).split("\n")) {
  if (line === "") continue;
  const go = JSON.parse(line);
  if (index++ % parts !== part || (only && !only.test(go.name))) continue;
  const markdown = given.get(go.name) as string;
  const [ts] = text.readPieces([{ markdown, place: "whole", source: go.source, writeBack: true }]);
  compared++;
  const at = `${go.source} ${go.name} ${JSON.stringify(markdown).slice(0, 200)}`;
  const differ = (cause: string, a: unknown, b: unknown) => note(cause, `${at}\n         go ${JSON.stringify(a)?.slice(0, 300)}\n         ts ${JSON.stringify(b)?.slice(0, 300)}`, markdown.length);
  const goWhy = go.refused ? strip(go.refused) : "", tsWhy = ts.refused ? strip(ts.refused.reason) : "";
  if (!goWhy !== !tsWhy) { differ(`refused by ${goWhy ? "go" : "ts"} alone: ${normal(goWhy || tsWhy)}`, goWhy, tsWhy); continue; }
  if (goWhy !== tsWhy) differ(`refusal words: ${normal(goWhy)} | ${normal(tsWhy)}`, goWhy, tsWhy);
  const broken = (ts.broken ?? []).map((b: any) => [b.type, b.id, b.line, b.rule, b.broke]), goBroken = (go.broken ?? []).map((b: any) => [b.Type, b.ID, b.Line, b.Rule, b.Broke]);
  if (JSON.stringify(broken) !== JSON.stringify(goBroken)) differ(`broken${goWhy ? " of a refused text" : ""}`, goBroken, broken);
  const gs = go.starts ?? [], tt = ts.starts ?? [];
  if (!goBroken.length && !goWhy && JSON.stringify(gs) !== JSON.stringify(tt)) differ(`starts${goWhy ? " of a refused text" : ""}`, [gs, (go.blocks ?? []).map(typesOf)], [tt, ts.blocks.map((b: any) => b.type.name)]);
  const gp = (go.places ?? []).map((p: any) => `${p.Path} ${p.Type} ${p.From}-${p.To}`), tp = ts.source.map((p: any) => `${p.path} ${p.type} ${p.from}-${p.to}`);
  if (!(goWhy && go.places === null) && gp.join() !== tp.join()) {
    const gk = gp.map((s: string) => s.replace(/ \S+$/, "")).join(), tk = tp.map((s: string) => s.replace(/ \S+$/, "")).join();
    if (gk !== tk) differ(`places: other blocks${goWhy ? " of a refused text" : broken.length ? " beside a broken one" : ""}`, gp, tp);
    else { const d = gp.flatMap((g: string, n: number) => g === tp[n] ? [] : [n]); for (const n of d) {
      const [, type, a] = gp[n].split(" "), b = tp[n].split(" ")[2];
      const [af, at2] = a.split(/(?<=\d)-/), [bf, bt] = b.split(/(?<=\d)-/);
      differ(`place of ${type}${af !== bf ? " from" : ""}${at2 !== bt ? " to" : ""}${goWhy ? " of a refused text" : ""}`, gp[n], tp[n]); } }
  }
  if (!goWhy && !goBroken.length) {
    if (go.links !== ts.links && go.source === "sent") differ("links", go.links, ts.links);
    if (go.cells !== ts.counts.cells) differ("cells", go.cells, ts.counts.cells);
    const w = go.written, t = ts.written;
    if (w && !w.refused && t && !t.refused && w.same !== t.same) differ(`written same: go ${w.same} ts ${t.same}`, w.markdown, [t.markdown, t.misread]);
    if (process.env.WORDS && w && t && w.markdown !== t.markdown) differ("written text", w.markdown, t.markdown);
    if (w && t && !w.refused && !t.refused && w.same && t.same && w.markdown !== t.markdown) {
      const count = (m: string) => { const c: Record<string, number> = {}; for (const x of m) if (/[!-/:-@[-`{-~]/.test(x)) c[x] = (c[x] ?? 0) + 1; return c; };
      const g = count(w.markdown), e = count(t.markdown);
      const more = Object.keys(e).filter((k) => e[k] > (g[k] ?? 0)), fewer = Object.keys(g).filter((k) => g[k] > (e[k] ?? 0));
      differ(more.length ? `written with more ${more.join(" ")}` : fewer.length ? `written with fewer ${fewer.join(" ")}` : "written with other blanks or order", w.markdown, t.markdown);
    }
    if (w && t && !w.refused !== !t.refused) differ(`written refused by ${w.refused ? "go" : "ts"} alone`, w.refused, t.refused);
  }
}
console.log(`compared ${compared}`);
if (process.env.OUT) await Bun.write(process.env.OUT, JSON.stringify([...causes]));
for (const [cause, { n, texts }] of [...causes].sort((a, b) => b[1].n - a[1].n)) console.log(`${String(n).padStart(5)} ${cause}\n${texts.sort().slice(0, shown).join("\n")}`);
