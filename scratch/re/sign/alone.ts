export {};
const P = process.env.PKGS ?? `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
const read = (markdown: string, place: string, footnotes?: string[], source = "stored") => text.readPieces([{ markdown, place, source, footnotes, writeBack: true }])[0];
const typed = ':::callout{#c1 kind="note" title="T"}\n';
const inside = ["```\none", "~~~\none", "```\none\n", "```", "```\none\n```", "```\none\n\n```", "```\n\none\n\n```", "    one", "- ```\n  one", "> ```\n> one", "<b>one", "\ufeffone", "# \ufeffone", "one", "| a |\n| - |", "-", "[^z]:", "***"];
const seats: Record<string, (t: string) => string> = {
  plain: (t) => t, list: (t) => "- " + t.replace(/\n/g, "\n  "), numbers: (t) => "1. " + t.replace(/\n/g, "\n   "),
  quote: (t) => "> " + t.replace(/\n/g, "\n> "), definition: (t) => "[^one]: " + t.replace(/\n/g, "\n    "),
  second: (t) => "- a\n\n  " + t.replace(/\n/g, "\n  "), typed: (t) => `${typed}${t}\n:::`, unclosed: (t) => `${typed}${t}`,
};
const follow = { paragraph: "w", quote: "> w", list: "- w", numbers: "1. w", definition: "[^two]: w", heading: "# w", rule: "***", code: "```\nw\n```", callout: `${typed.replace("c1", "c2")}w\n:::`, table: "| w |\n| - |", none: "" };
const shape = (blocks: readonly any[]) => JSON.stringify(blocks.map((b) => b.toJSON())).replace(/"blockId":(?:null|"[^"]*"),?/g, "");
let n = 0, open = 0; const seen: string[] = [];
for (const [s, f] of Object.entries(seats)) for (const t of inside) if (!process.argv[2] || process.argv[2] === s) for (const gap of ["\n", "\n\n", "\n\n\n"]) for (const [k, after] of Object.entries(follow)) for (const before of ["so[^one] rain\n\n", ""]) {
  if (after === "" && gap !== "\n") continue;
  const own = f(t);
  if (gap === "\n" && after !== "") continue;
  if (k === "list" && (s === "list" || s === "second") || k === "numbers" && s === "numbers") continue;
  const whole = `${before}${own}${gap}${after}${before ? "" : "\n\nso[^one]"}\n`;
  const all = read(whole, "whole"); if (all.kind !== "answered") continue;
  for (const notes of [undefined, ["one"]]) for (const end of ["", "\n", gap]) {
    n++;
    const alone = read(own + end, before ? "inside" : "opening", notes as any);
    if (alone.kind === "open") { open++; continue; }
    const lead = before ? 1 : 0;
    const want = all.blocks.slice(lead, lead + alone.blocks.length);
    if (shape(alone.blocks) !== shape(want)) seen.push(`${s} ${JSON.stringify(t)} gap ${gap.length} then ${k} before ${before !== ""} notes ${notes} end ${JSON.stringify(end)}: ${alone.kind} ${alone.blocks.map(String).join(";").slice(0, 90)} | whole ${want.map(String).join(";").slice(0, 90)}`);
  }
}
console.log(n, "read,", open, "open,", seen.length, "other"); for (const line of seen.slice(0, 80)) console.log(line);
