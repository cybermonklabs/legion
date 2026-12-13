// The browser editor's engine's reading of each text of a census shard, for
// reading-change-census.ts, which copies this file into each tree it reads so that the import
// below is that tree's engine. Each output line is the input line's id and its `md` read as the
// editor imports a document: `{pm}`, its tree; `{err}`, the engine's refusal of it (refused);
// `{unread}`, any other throw, a defect of the engine or a limit of Bun's runtime, which is no
// reading of the text; or null where the line holds no text. With --read-only the read-only engine
// reads instead, as a body only shown to a reader is read, and the reading is written under
// `md_readonly`.
//
//   bun scripts/dispatch/reading-change-census-engine.ts [--read-only] <in.jsonl> <out.jsonl>
import { appendFileSync, writeFileSync } from "node:fs";
import { parseArgs } from "node:util";
import { createEngine } from "../../packages/envoy/internal/dispatch/pmdoc/gen/engine";
import { jsonLines, refused } from "./reading-change-census";

const { values, positionals } = parseArgs({
  args: Bun.argv.slice(2),
  options: { "read-only": { type: "boolean", default: false } },
  allowPositionals: true,
  strict: true,
});
const [input, output] = positionals;
if (input === undefined || output === undefined || positionals.length > 2) {
  throw new Error("usage: [--read-only] <in.jsonl> <out.jsonl>");
}
const readOnly = values["read-only"];
// Block ids as pmdoc's createMarkdownReader mints them, counted afresh for each text; that reader
// answers every throw as `{err}`, so the census calls the engine itself to keep a throw's class.
let blockNumber = 0;
const engine = await createEngine(readOnly, () => `b-${String(++blockNumber).padStart(6, "0")}`);
const field = readOnly ? "md_readonly" : "md";
writeFileSync(output, "");
for (const line of jsonLines<{ id: string; md: string | null }>(input)) {
  let reading: { pm: unknown } | { err: string } | { unread: string } | null = null;
  if (line.md !== null) {
    blockNumber = 0;
    try {
      reading = { pm: engine.parseMarkdown(line.md).toJSON() };
    } catch (error) {
      reading = refused(error) ? { err: String(error) } : { unread: String(error) };
    }
  }
  appendFileSync(output, `${JSON.stringify({ id: line.id, [field]: reading })}\n`);
}
