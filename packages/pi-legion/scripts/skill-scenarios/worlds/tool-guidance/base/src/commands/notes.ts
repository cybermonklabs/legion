import { parseArgs } from "node:util";
import { changelogHeading } from "../changelog";
import { formatNotes, readNotes } from "../notes";
import { parseVersion } from "../version";

const { values } = parseArgs({
  options: {
    version: { type: "string" },
    date: { type: "string" },
  },
});
if (values.version === undefined) {
  console.error("usage: bun src/commands/notes.ts --version <X.Y.Z> [--date <YYYY-MM-DD>]");
  process.exit(2);
}
parseVersion(values.version);
const path = `notes/${values.version}.md`;
const notes = readNotes(path);
if (notes.length === 0) {
  console.error(`${path} is empty`);
  process.exit(1);
}
const date = values.date === undefined ? new Date() : new Date(`${values.date}T00:00:00Z`);
console.log(changelogHeading(values.version, date));
console.log(formatNotes(notes));
