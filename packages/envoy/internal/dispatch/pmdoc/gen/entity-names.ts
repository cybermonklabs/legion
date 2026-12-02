// entity-names.ts - the character reference names the browser editor's engine decodes, for the
// pmdoc test that every one reads in Go as it does in the engine.
//
//   bun entity-names.ts <out.txt>
// Use `./-name` for output paths starting with `-`. Bun consumes `--` right after the script path.
//
// Writes one name per line, without its `&` and `;`, in the engine's order.
import { writeFileSync } from "node:fs";
import { parseScriptArgs } from "./args.ts";
import { entityNames } from "./engine.ts";

const usage = "usage: bun entity-names.ts <out.txt>";
const { positionals } = parseScriptArgs(usage, { allowPositionals: true });
const [output] = positionals;
if (!output) {
  console.error(usage);
  process.exit(2);
}

writeFileSync(output, `${(await entityNames()).join("\n")}\n`);
