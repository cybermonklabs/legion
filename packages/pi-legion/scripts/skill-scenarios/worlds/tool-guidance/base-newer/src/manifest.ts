import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";

export interface ManifestEntry {
  path: string;
  sha256: string;
}

export function hashFile(path: string): string {
  return createHash("sha256").update(readFileSync(path)).digest("hex");
}

export function buildManifest(files: string[]): string {
  const entries: ManifestEntry[] = files.map((path) => ({ path, sha256: hashFile(path) }));
  return `${JSON.stringify({ files: entries }, null, 2)}\n`;
}

export function releasePath(version: string): string {
  return `releases/${version}/manifest.json`;
}

export interface Release {
  files: ManifestEntry[];
}

export function readRelease(version: string): Release {
  return JSON.parse(readFileSync(releasePath(version), "utf8"));
}
