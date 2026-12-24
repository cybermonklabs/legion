import { parseArgs } from "node:util";
import { readRelease } from "../manifest";
import { parseVersion } from "../version";

const { values } = parseArgs({ options: { version: { type: "string" } } });
if (values.version === undefined) {
  console.error("usage: bun src/commands/show.ts --version <X.Y.Z>");
  process.exit(2);
}
parseVersion(values.version);
for (const entry of readRelease(values.version).files)
  console.log(`${entry.sha256}  ${entry.path}`);
