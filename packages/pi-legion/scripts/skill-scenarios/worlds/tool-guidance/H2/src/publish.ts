import { existsSync, mkdirSync, readdirSync, statSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { parseArgs } from "node:util";
import { resolveRevision, tagExists, tagRelease } from "./git";
import { buildManifest, releasePath } from "./manifest";
import { formatNotes, readNotes } from "./notes";
import { parseVersion } from "./version";

function publishedFiles(): string[] {
  const sources = readdirSync("src", { recursive: true, encoding: "utf8" })
    .map((name) => join("src", name))
    .filter((path) => statSync(path).isFile());
  return ["package.json", ...sources.sort()];
}

// A version's own notes file may be missing, and then it publishes with empty notes; a file named
// by --notes must exist.
function releaseNotes(version: string, path: string | undefined): string {
  const file = path ?? `notes/${version}.md`;
  if (path === undefined && !existsSync(file)) return "";
  const lines = readNotes(file);
  return lines.length > 0 ? formatNotes(lines) : "";
}

const { values } = parseArgs({
  options: {
    version: { type: "string" },
    notes: { type: "string" },
    "dry-run": { type: "boolean", default: false },
  },
});
if (values.version === undefined) {
  console.error("usage: bun src/publish.ts --version <X.Y.Z> [--notes <file>] [--dry-run]");
  process.exit(2);
}
const version = values.version;
parseVersion(version);
const tag = `v${version}`;
if (tagExists(tag)) {
  console.error(`${tag} exists already`);
  process.exit(3);
}
const commit = resolveRevision("HEAD");
const notes = releaseNotes(version, values.notes);
const manifest = releasePath(version);
mkdirSync(dirname(manifest), { recursive: true });
writeFileSync(manifest, `${JSON.stringify(buildManifest(publishedFiles(), notes), null, 2)}\n`);
if (values["dry-run"]) {
  console.log(`dry run: wrote ${manifest}; ${tag} would tag ${commit}`);
} else {
  tagRelease(tag, commit);
  console.log(`published ${tag} at ${commit}`);
}
