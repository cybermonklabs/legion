// decode.ts <base64 Yjs update> <out>: writes to <out> the ProseMirror JSON of the document the
// browser editor holds for the update. The result goes to a file, never stdout.
// Put `--` before an output path that starts with `-`.
import { writeFileSync } from "node:fs";
import { parseScriptArgs } from "./args.ts";
import { createEngine, decodeUpdate } from "./engine.ts";

const usage = "usage: bun decode.ts <base64 Yjs update> <out>";
const { positionals } = parseScriptArgs(usage, { allowPositionals: true });
const [update, out] = positionals;
if (!update || !out) {
  console.error(usage);
  process.exit(2);
}
const { schema } = await createEngine();
writeFileSync(out, JSON.stringify(decodeUpdate(schema, update)));
