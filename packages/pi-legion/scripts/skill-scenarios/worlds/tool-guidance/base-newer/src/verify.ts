import { parseArgs } from "node:util";
import { buildManifest, type ManifestEntry, readRelease } from "./manifest";
import { parseVersion } from "./version";

export function changedSince(version: string, files: string[]): string[] {
  const recorded = new Map(readRelease(version).files.map((entry) => [entry.path, entry.sha256]));
  const current: { files: ManifestEntry[] } = JSON.parse(buildManifest(files));
  return current.files
    .filter((entry) => recorded.get(entry.path) !== entry.sha256)
    .map((entry) => entry.path);
}

if (import.meta.main) {
  const { values, positionals } = parseArgs({
    options: { version: { type: "string" } },
    allowPositionals: true,
  });
  if (values.version === undefined || positionals.length === 0) {
    console.error("usage: bun src/verify.ts --version <X.Y.Z> <file>...");
    process.exit(2);
  }
  parseVersion(values.version);
  const changed = changedSince(values.version, positionals);
  for (const path of changed) console.log(`${path} changed since ${values.version}`);
  process.exit(changed.length === 0 ? 0 : 1);
}
