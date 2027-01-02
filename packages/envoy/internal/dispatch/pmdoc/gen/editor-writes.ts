import { closeSync, openSync, readFileSync, writeSync } from "node:fs";
import { resolve } from "node:path";
import { lines } from "./lines.ts";

type Writer = (doc: object) => string | Promise<string>;

const [schema, module, input, output, ...more] = process.argv.slice(2);
if (!schema || !module || !input || !output || more.length > 0) {
  console.error(
    "usage: bun editor-writes.ts <blocks.json> <writer module> <read.jsonl> <out.jsonl>"
  );
  process.exit(2);
}
const { createWriter }: { createWriter(blockSchema: object): Writer | Promise<Writer> } =
  await import(resolve(module));
const write = await createWriter(JSON.parse(readFileSync(schema, "utf8")));
const out = openSync(output, "w");
for (const line of lines(input)) {
  if (!line.trim()) continue;
  const { id, md } = JSON.parse(line) as { id: string; md: { pm?: object } };
  const row: { id: string; text: string | null; err?: string } = { id, text: null };
  if (md.pm) {
    try {
      row.text = await write(md.pm);
    } catch (error) {
      row.err = String(error);
    }
  }
  const text = Buffer.from(`${JSON.stringify(row)}\n`);
  if (writeSync(out, text) !== text.length) throw new Error(`short write to ${output}`);
}
closeSync(out);
process.exit(0);
