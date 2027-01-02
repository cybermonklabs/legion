import { closeSync, openSync, writeSync } from "node:fs";
import { documentFromJSON } from "@legion/proof-editor/document-json";
import { parseScriptArgs } from "./args.ts";
import { createMarkdownReader } from "./engine.ts";
import { lines } from "./lines.ts";

const usage = "usage: bun differential.ts [--read-only] <in.jsonl> <out.jsonl> <field>...";
const { positionals, values } = parseScriptArgs(usage, {
  options: { "read-only": { type: "boolean", default: false } },
  allowPositionals: true,
});
const readOnly = values["read-only"];
const [input, output, ...fields] = positionals;
if (!input || !output || fields.length === 0) {
  console.error(usage);
  process.exit(2);
}
const { schema, readMarkdown } = await createMarkdownReader(readOnly);
const suffix = readOnly ? "_readonly" : "";

const out = openSync(output, "w");
for (const line of lines(input)) {
  if (!line.trim()) continue;
  const record = JSON.parse(line);
  const read: Record<string, unknown> = { id: record.id };
  for (const field of fields) {
    const markdown = record[field];
    const key = field + suffix;
    if (field === "md" && record.doc) {
      read[key] = readOnly ? null : { pm: documentFromJSON(schema, record.doc).toJSON() };
      continue;
    }
    if (typeof markdown !== "string") {
      read[key] = null;
      continue;
    }
    read[key] = readMarkdown(markdown);
  }
  const text = `${JSON.stringify(read)}\n`;
  const length = Buffer.byteLength(text);
  const written = writeSync(out, text);
  if (written !== length) {
    throw new Error(`short write to ${output}: ${written} of ${length} bytes`);
  }
}
closeSync(out);
