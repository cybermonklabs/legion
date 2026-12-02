// edit-blocks.ts <base64 Yjs update> <out>: loads the live document as the browser editor's sync
// plugin does (initProseMirrorDoc), types "x" at the end of the first header cell, "y" at the end
// of the first body cell and "z" at the end of the first code block, sets the first image's alt
// text to "alt2", writes the edit back as that plugin does (updateYFragment, with the mapping that
// keeps untouched nodes), and writes the resulting update's bytes to <out>, never stdout.
// The plugin rewrites each node an edit touches with the attributes the editor holds, so each of
// those carries its schema's defaults into the live document.
// Put `--` before an output path that starts with `-`.
import { writeFileSync } from "node:fs";
import { parseArgs } from "node:util";
import { createEngine, editUpdate } from "./engine.ts";

const usage = "usage: bun edit-blocks.ts <base64 Yjs update> <out>";
let positionals: string[];
try {
  ({ positionals } = parseArgs({
    args: process.argv.slice(2),
    strict: true,
    allowPositionals: true,
  }));
} catch (error) {
  console.error(`${(error as Error).message}\n${usage}`);
  process.exit(2);
}
const [update, out] = positionals;
if (!update || !out) {
  console.error(usage);
  process.exit(2);
}
const { schema } = await createEngine();
writeFileSync(out, editUpdate(schema, update));
