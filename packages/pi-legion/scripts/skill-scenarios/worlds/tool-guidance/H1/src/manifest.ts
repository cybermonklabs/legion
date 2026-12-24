import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";

export interface ManifestEntry {
  path: string;
  sha256: string;
}

export function hashFile(path: string): string {
  return createHash("sha256").update(readFileSync(path)).digest("hex");
}

export interface Manifest {
  files: ManifestEntry[];
  notes: string;
}

export function buildManifest(files: string[], notes = ""): Manifest {
  return { files: files.map((path) => ({ path, sha256: hashFile(path) })), notes };
}

export function releasePath(version: string): string {
  return `releases/${version}/manifest.json`;
}

export function readRelease(version: string): string {
  return readFileSync(releasePath(version), "utf8");
}
