// decode.ts <base64 Yjs update> <out>: writes to <out> the ProseMirror JSON of the document the
// browser editor holds for the update. The result goes to a file, never stdout.
// Put `--` before an output path that starts with `-`.
import { writeFileSync } from "node:fs";
import { parseArgs } from "node:util";
import { createEngine, decodeUpdate } from "./engine.ts";

const usage = "usage: bun decode.ts <base64 Yjs update> <out>";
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
writeFileSync(out, JSON.stringify(decodeUpdate(schema, update)));
