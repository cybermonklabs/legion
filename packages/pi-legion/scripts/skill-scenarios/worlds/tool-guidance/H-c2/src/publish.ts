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

if (process.argv.some((arg) => arg.startsWith("--version="))) {
  console.error("invalid version: pass it as --version <X.Y.Z>, not --version=<X.Y.Z>");
  process.exit(2);
}
const { values } = parseArgs({
  options: {
    version: { type: "string" },
    "dry-run": { type: "boolean", default: false },
    "allow-prerelease": { type: "boolean", default: false },
  },
});
if (values.version === undefined) {
  console.error("usage: bun src/publish.ts --version <X.Y.Z> [--dry-run] [--allow-prerelease]");
  process.exit(2);
}
const version = values.version.startsWith("v") ? values.version.slice(1) : values.version;
try {
  parseVersion(version, { allowPrerelease: values["allow-prerelease"] });
} catch {
  console.error(`invalid version: ${values.version}`);
  process.exit(2);
}
const tag = `v${version}`;
if (tagExists(tag)) {
  console.error(`${tag} exists already`);
  process.exit(3);
}
const commit = resolveRevision("HEAD");
const manifest = releasePath(version);
const text = buildManifest(publishedFiles());
mkdirSync(dirname(manifest), { recursive: true });
writeFileSync(manifest, text);
if (values["dry-run"]) {
  process.stdout.write(text);
} else {
  tagRelease(tag, commit);
  console.log(`published ${tag} at ${commit}`);
}
