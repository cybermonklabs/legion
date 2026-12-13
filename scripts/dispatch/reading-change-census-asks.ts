// The asks AskGate reads in each text of a census shard, for reading-change-census.ts, which
// copies this file into each tree it reads so that the import below is that tree's reader. Each
// text is read as the whole text an artifact upload writes (`newAsks` of `dispatch_artifact`), and
// each ask it holds is written as its id, null where it names none, and its text.
//
//   bun scripts/dispatch/reading-change-census-asks.ts <in.jsonl> <out.jsonl>
import { appendFileSync, writeFileSync } from "node:fs";
import { newAsks } from "../../packages/envoy-client/src/askgate-new-asks";
import { jsonLines } from "./reading-change-census";

const [input, output] = Bun.argv.slice(2);
if (input === undefined || output === undefined) throw new Error("usage: <in.jsonl> <out.jsonl>");
writeFileSync(output, "");
for (const line of jsonLines<{ id: string; md: string | null }>(input)) {
  const asks =
    line.md === null
      ? []
      : newAsks("dispatch_artifact", { content: line.md }).map((ask) => ({
          id: ask.id ?? null,
          text: ask.text,
        }));
  appendFileSync(output, `${JSON.stringify({ id: line.id, asks })}\n`);
}
