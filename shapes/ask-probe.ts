// Print the ask blocks contracts' readAskBlocks finds in each Markdown of an asks file, read as
// typedBlockOpeners reads a document (dispatch-block-ref.ts), with the reader of the revision given.
// Usage: bun ask-probe.ts <dispatch-block-reader.ts> <asks.json>
import { readFileSync } from "node:fs";

const [readerPath, asksPath] = process.argv.slice(2);
// The reader is a file of a revision named at run time, so it cannot be imported statically.
const { readAskBlocks } = await import(readerPath ?? "");
const TYPED_OPENER = /^(:{3,})([A-Za-z0-9_-]+)\{.*\}$/s;
const shapes: { name: string; markdown: string }[] = JSON.parse(readFileSync(asksPath ?? "", "utf8"));
for (const shape of shapes) {
  const lines = shape.markdown.split("\n").map((line) => line.replace(/\r$/, ""));
  const blocks: { opener: string; frame: { type: string } }[] = readAskBlocks(lines, {
    frontMatter: true,
    wholeText: true,
    bodies: false,
    typedOpener: (text: string) => {
      const [, colons, type] = TYPED_OPENER.exec(text) ?? [];
      return colons === undefined || type === undefined ? undefined : { colons: colons.length, name: "ask", type };
    },
  });
  const ids = blocks.filter((block) => block.frame.type === "ask").map((block) => /#([^\s}]+)/.exec(block.opener)?.[1]);
  console.log(`${shape.name}\t${JSON.stringify(ids)}`);
}
