import { parseArgs } from "node:util";
import { readRelease } from "./manifest";
import { parseVersion } from "./version";

export function recordedNotes(version: string): string {
  const release: { notes?: string } = JSON.parse(readRelease(version));
  return release.notes ?? "";
}

if (import.meta.main) {
  const { values } = parseArgs({ options: { version: { type: "string" } } });
  if (values.version === undefined) {
    console.error("usage: bun src/preview.ts --version <X.Y.Z>");
    process.exit(2);
  }
  parseVersion(values.version);
  console.log(recordedNotes(values.version));
}
