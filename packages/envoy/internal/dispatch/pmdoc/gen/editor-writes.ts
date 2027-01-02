import { closeSync, openSync, readFileSync } from "node:fs";
import { resolve } from "node:path";
import { lines, writeRow } from "./lines.ts";

type Writer = (doc: object) => string | Promise<string>;

const [schema, module, page, texts, input, output, ...more] = process.argv.slice(2);
if (!schema || !module || page === undefined || !texts || !input || !output || more.length > 0) {
  console.error(
    "usage: bun editor-writes.ts <blocks.json> <writer module> <the page's writer module, or ''> <texts.jsonl> <read.jsonl> <out.jsonl>"
  );
  process.exit(2);
}
const blockSchema: object = JSON.parse(readFileSync(schema, "utf8"));
const loaded = async (path: string): Promise<Writer> => {
  const writer: { createWriter(blockSchema: object): Writer | Promise<Writer> } = await import(
    resolve(path)
  );
  return writer.createWriter(blockSchema);
};
const write = await loaded(module);
const pageWrites = page && page !== module ? await loaded(page) : undefined;
const attempted = async (writer: Writer, doc: object) => {
  try {
    return { text: await writer(doc) };
  } catch (error) {
    return { text: null, err: String(error) };
  }
};
const oneInTwenty = (text: string) => Bun.hash.crc32(text) % 20 === 0;

const out = openSync(output, "w");
const sources = lines(texts);
for (const line of lines(input)) {
  const source: { id: string; md: string; doc?: object } = JSON.parse(sources.next().value ?? "{}");
  const { id, md }: { id: string; md: { pm?: object } } = JSON.parse(line);
  if (source.id !== id) throw new Error(`${input} does not follow ${texts} at ${id}`);
  const row = { id, ...(md.pm ? await attempted(write, md.pm) : { text: null }) };
  if (!md.pm || !page || !(source.doc || oneInTwenty(source.md))) writeRow(out, row);
  else {
    const own = pageWrites ? await attempted(pageWrites, md.pm) : row;
    writeRow(out, { ...row, page: own.text });
  }
}
closeSync(out);
process.exit(0);
