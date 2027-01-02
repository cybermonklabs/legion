import { readFileSync } from "node:fs";
const P = process.argv[2];
const { createHeadlessProof } = await import(`${P}/proof-editor/src/lib-headless.ts`);
const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const engine = await createHeadlessProof({ blockSchema, blockId: () => "b-1" });
const lists = { nestedDeep: ["- a", "  - b", "    - c"], emptyNested: ["-", "  - b"], twoNested: ["- a", "", "- b", "  - c"], spacedNested: ["- a", "", "  - b"], onLineEmpty: ["- -"], nestedTwo: ["- a", "  - b", "  - c"], nestedSpread: ["- a", "  - b", "", "  - c"], quoteNested: ["- a", "  > - q"], twoBlocks: ["- a", "", "  b"], quoteAfter: ["- a", "  > q"], empty: ["-"], word: ["- a"], two: ["- a", "- b"], twoEmpty: ["- a", "-"], three: ["3) a"], nested: ["- a", "  - b"], nestedEmpty: ["- a", "  -"], onLine: ["- - a"], code: ["- ```", "  x", "  ```"], codeAfter: ["- a", "  ```", "  x", "  ```"], head: ["- # h"], quote: ["- > q"], rule: ["- ***"], callout: ["- :::callout{}", "  a", "  :::"], note: ["- [^n]: k"], noteAfter: ["- a", "  [^n]: k"], task: ["- [x] a"], table: ["- | a |", "  | - |"], html: ["- <b>", ] } as Record<string, string[]>;
const nexts = { item: ["- z"], itemTwo: ["- z", "  - y"], itemEmpty: ["-"], end: [], para: ["p"], head: ["# h"], setext: ["h\\", "i", "==="], quote: ["> q"], quotedEmpty: ["> +"], quotedThree: ["> 3. q"], code: ["```", "x", "```"], rule: ["***"], callout: [":::callout{}", "p", ":::"], emptyCallout: [":::callout{}", ":::"], list: ["+ c"], emptyList: ["+"], two: ["2. c"], note: ["[^m]: k"], table: ["| t |", "| - |"] } as Record<string, string[]>;
const wraps: Record<string, (b: string[]) => string[]> = {
  quote: (b) => b.map((l) => `> ${l}`), deep: (b) => b.map((l) => `> > ${l}`),
  callout: (b) => ["> :::callout{}", ...b.map((l) => `> ${l}`), "> :::"],
  item: (b) => b.map((l, i) => `> ${i ? "  " : "* "}${l}`), afterWord: (b) => ["> * w", ...b.map((l) => `>   ${l}`)],
  inItem: (b) => b.map((l, i) => `${i ? "  " : "* "}> ${l}`),
  inItemCallout: (b) => ["> * :::callout{}", ...b.map((l) => `>   ${l}`), ">   :::"], calloutItem: (b) => ["> :::callout{}", ...b.map((l, i) => `> ${i ? "  " : "* "}${l}`), "> :::"],
  quoteInCallout: (b) => [":::callout{}", ...b.map((l) => `> ${l}`), ":::"], deepCallout: (b) => ["> :::callout{}", ...b.map((l) => `> > ${l}`), "> :::"],
  plain: (b) => b, plainCallout: (b) => [":::callout{}", ...b, ":::"], plainNote: (b) => b.map((l, i) => `${i ? "    " : "[^f]: "}${l}`), noteCallout: (b) => ["> [^f]: :::callout{}", ...b.map((l) => `>     ${l}`), ">     :::"],
  plainNoteCallout: (b) => ["[^f]: :::callout{}", ...b.map((l) => `    ${l}`), "    :::"], noteQuoteCallout: (b) => ["[^f]: > :::callout{}", ...b.map((l) => `    > ${l}`), "    > :::"], noteItem: (b) => b.map((l, i) => `> ${i ? "      " : "[^f]: * "}${l}`), plainNoteItem: (b) => b.map((l, i) => `${i ? "      " : "[^f]: * "}${l}`),
  calloutNote: (b) => ["> :::callout{}", ...b.map((l, i) => `> ${i ? "    " : "[^f]: "}${l}`), "> :::"], quoteItemQuote: (b) => b.map((l, i) => `> ${i ? "  " : "* "}> ${l}`),
  note: (b) => b.map((l, i) => `> ${i ? "    " : "[^f]: "}${l}`), inNote: (b) => b.map((l, i) => `${i ? "    " : "[^f]: "}> ${l}`),
};
const json = (d: any) => JSON.stringify(d.toJSON());
let right = 0, wrong = 0; const bad: Record<string, string[]> = {};
for (const [wn, wrap] of Object.entries(wraps)) for (const [ln, l] of Object.entries(lists)) for (const [nn, n] of Object.entries(nexts)) for (const gap of [[], [""], ["", ""], ["", "", ""]]) {
  const t = wrap([...l, ...gap, ...n]).join("\n");
  let d; try { d = engine.parseMarkdown(t); } catch { continue; }
  const w = engine.serializeMarkdown(d); let ok = false; try { ok = json(engine.parseMarkdown(w)) === json(d); } catch {}
  ok ? right++ : wrong++;
  console.log(JSON.stringify({ id: `${wn}/${ln}/${nn}/${gap.length}`, ok, t, w }));
}
console.error(`${right} right, ${wrong} wrong`);
process.exit(0);
