import { mkdirSync, readdirSync, statSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { parseArgs } from "node:util";
import { resolveRevision, tagExists, tagRelease } from "./git";
import { buildManifest, releasePath } from "./manifest";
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
    "dry-run": { type: "boolean", default: false },
  },
});
if (values.version === undefined) {
  console.error("usage: bun src/publish.ts --version <X.Y.Z> [--dry-run]");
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
const manifest = releasePath(version);
mkdirSync(dirname(manifest), { recursive: true });
writeFileSync(manifest, buildManifest(publishedFiles()));
if (values["dry-run"]) {
  console.log(`dry run: wrote ${manifest}; ${tag} would tag ${commit}`);
} else {
  tagRelease(tag, commit);
  console.log(`published ${tag} at ${commit}`);
}
