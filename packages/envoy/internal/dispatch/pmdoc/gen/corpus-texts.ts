import { readdirSync, readFileSync } from "node:fs";
import { join, parse } from "node:path";

const [testdata, ...directories] = process.argv.slice(2);
if (!testdata || directories.length === 0) {
  console.error("usage: bun corpus-texts.ts <testdata> <directory>...");
  process.exit(2);
}
const order = new Intl.Collator("en", { sensitivity: "variant" }).compare;
for (const directory of directories) {
  for (const file of readdirSync(join(testdata, directory)).sort(order)) {
    const { name, ext } = parse(file);
    const id = `${directory}:${name}`;
    const content = () => readFileSync(join(testdata, directory, file), "utf8");
    if (ext === ".md") console.log(JSON.stringify({ id, md: content() }));
    if (ext === ".json") console.log(JSON.stringify({ id, md: "", doc: JSON.parse(content()) }));
  }
}
