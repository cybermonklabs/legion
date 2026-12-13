// AskGate's question blocks in each text of a census shard, for reading-change-census.ts, which
// copies this file into each tree it reads so that the import below is that tree's reader. Each
// text is read as `newAsks` reads the whole text an artifact upload writes (scanAsks: its line
// endings made line feeds, its front matter read, one leading byte order mark dropped), and each
// block is written as its id, null where it names none, and the attributes its opening line
// writes, in name order: which asks the text opens, and not what each asks.
//
//   bun scripts/dispatch/reading-change-census-asks.ts <in.jsonl> <out.jsonl>
import { appendFileSync, writeFileSync } from "node:fs";
import { questionBlocks } from "../../packages/envoy-client/src/markdown";
import { jsonLines } from "./reading-change-census";

const [input, output] = Bun.argv.slice(2);
if (input === undefined || output === undefined) throw new Error("usage: <in.jsonl> <out.jsonl>");
writeFileSync(output, "");
for (const line of jsonLines<{ id: string; md: string | null }>(input)) {
  const blocks =
    line.md === null
      ? []
      : questionBlocks(line.md.replace(/\r\n?/g, "\n"), true, true).map((block) => ({
          id: block.id ?? null,
          attributes: Object.fromEntries(
            Object.entries(block.attributes).sort(([left], [right]) => (left < right ? -1 : 1))
          ),
        }));
  appendFileSync(output, `${JSON.stringify({ id: line.id, blocks })}\n`);
}
