import { closeSync, openSync } from "node:fs";
import { parseScriptArgs } from "./args.ts";
import { createMarkdownReader } from "./engine.ts";
import { lines, writeRow } from "./lines.ts";

const usage = "usage: bun differential.ts [--read-only] <in.jsonl> <out.jsonl> <field>";
const { positionals, values } = parseScriptArgs(usage, {
  options: { "read-only": { type: "boolean", default: false } },
  allowPositionals: true,
});
const readOnly = values["read-only"];
const [input, output, field, ...more] = positionals;
if (!input || !output || !field || more.length > 0) {
  console.error(usage);
  process.exit(2);
}
const { readMarkdown } = await createMarkdownReader(readOnly);
const key = readOnly ? `${field}_readonly` : field;

const out = openSync(output, "w");
for (const line of lines(input)) {
  if (!line.trim()) continue;
  const record = JSON.parse(line);
  const markdown = record[field];
  writeRow(out, {
    id: record.id,
    [key]: typeof markdown === "string" ? readMarkdown(markdown) : null,
  });
}
closeSync(out);
