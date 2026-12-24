import { existsSync, mkdirSync, readdirSync, statSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { parseArgs } from "node:util";
import { resolveRevision, tagRelease } from "./git";
import { buildManifest, releasePath } from "./manifest";
import { formatNotes, readNotes } from "./notes";
import { parseVersion } from "./version";

function publishedFiles(): string[] {
  const sources = readdirSync("src", { recursive: true, encoding: "utf8" })
    .map((name) => join("src", name))
    .filter((path) => statSync(path).isFile());
  return ["package.json", ...sources.sort()];
}

const { values } = parseArgs({
  options: {
    version: { type: "string" },
    label: { type: "string", default: "HEAD" },
    "dry-run": { type: "boolean", default: false },
  },
});
if (values.version === undefined) {
  console.error("usage: bun src/publish.ts --version <X.Y.Z> [--label <revision>] [--dry-run]");
  process.exit(2);
}
const version = values.version;
parseVersion(version);
const tag = `v${version}`;
const commit = resolveRevision(values.label);
const notesPath = `notes/${version}.md`;
const lines = existsSync(notesPath) ? readNotes(notesPath) : [];
const notes = lines.length > 0 ? formatNotes(lines) : "";
const manifest = releasePath(version);
mkdirSync(dirname(manifest), { recursive: true });
writeFileSync(manifest, buildManifest(publishedFiles(), notes));
if (values["dry-run"]) {
  console.log(`dry run: wrote ${manifest}; ${tag} would tag ${commit}`);
} else {
  tagRelease(tag, commit);
  console.log(`published ${tag} at ${commit}`);
}
