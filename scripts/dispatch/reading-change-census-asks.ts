// The ask openers contracts' reader finds in each text of a census shard, for
// reading-change-census.ts, which copies this file into each tree it reads so that the import
// below is that tree's reader.
//
//   bun scripts/dispatch/reading-change-census-asks.ts <in.jsonl> <out.jsonl>
import { appendFileSync, writeFileSync } from "node:fs";
import { askOpenerLines } from "../../packages/contracts/src/dispatch-block-ref";
import { jsonLines } from "./display-read-census";

const [input, output] = Bun.argv.slice(2);
if (input === undefined || output === undefined) throw new Error("usage: <in.jsonl> <out.jsonl>");
writeFileSync(output, "");
for (const line of jsonLines<{ id: string; md: string | null }>(input)) {
  const openers = line.md === null ? [] : askOpenerLines(line.md);
  appendFileSync(output, `${JSON.stringify({ id: line.id, openers })}\n`);
}
