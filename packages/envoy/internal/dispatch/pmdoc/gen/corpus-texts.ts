import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

const [testdata, ...directories] = process.argv.slice(2);
if (!testdata || directories.length === 0) {
  console.error("usage: bun corpus-texts.ts <testdata> <directory>...");
  process.exit(2);
}
const order = new Intl.Collator("en", { sensitivity: "variant" }).compare;
for (const directory of directories) {
  const files = readdirSync(join(testdata, directory)).filter((file) => file.endsWith(".md"));
  for (const file of files.sort(order)) {
    const md = readFileSync(join(testdata, directory, file), "utf8");
    console.log(JSON.stringify({ id: `${directory}:${file.slice(0, -3)}`, md }));
  }
}
