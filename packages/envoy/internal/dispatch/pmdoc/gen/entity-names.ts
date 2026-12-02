// entity-names.ts - the character reference names the browser editor's engine decodes, for the
// pmdoc test that every one reads in Go as it does in the engine.
//
//   bun entity-names.ts <out.txt>
// Put `--` before an output path that starts with `-`.
//
// Writes one name per line, without its `&` and `;`, in the engine's order.
import { writeFileSync } from "node:fs";
import { parseArgs } from "node:util";
import { entityNames } from "./engine.ts";

const usage = "usage: bun entity-names.ts <out.txt>";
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
const [output] = positionals;
if (!output) {
  console.error(usage);
  process.exit(2);
}

writeFileSync(output, `${(await entityNames()).join("\n")}\n`);
