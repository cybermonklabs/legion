// Both current sources and immutable historical sources use the same declaration parsers.
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import {
  type Declaration,
  type ScanRequest,
  type ScanResult,
  scanTypeScript,
} from "../../packages/contracts/scripts/contracts-scan";
import { BASE_REF, type Base, baseText } from "./base";
import { spawn } from "./spawn";

const COMMAND_ROOT = resolve(import.meta.dir, "../..");

/** The Go half, executed from the command's pinned tools module, not a snapshot's tooling. */
export function goScan(root: string, files: string[], request: ScanRequest): ScanResult | string {
  if (files.length === 0) return { files: 0, declarations: [], failures: [] };
  const ran = spawn(
    ["go", "-C", "tools", "run", "./contractscan", root],
    COMMAND_ROOT,
    { GOWORK: "off" },
    JSON.stringify({ ...request, files })
  );
  if (ran.exitCode !== 0)
    return `GOWORK=off go -C tools run ./contractscan exited ${ran.exitCode}: ${ran.stderr.trim()}`;
  try {
    return JSON.parse(ran.stdout) as ScanResult;
  } catch (error) {
    return `GOWORK=off go -C tools run ./contractscan printed no JSON result: ${error instanceof Error ? error.message : String(error)}`;
  }
}

export function scanDeclarations(
  root: string,
  files: readonly string[],
  request: ScanRequest
): ScanResult {
  const typescript = scanTypeScript(root, files, request);
  const go = goScan(
    root,
    files.filter((file) => file.endsWith(".go")),
    request
  );
  if (typeof go === "string") throw new Error(go);
  return {
    files: typescript.files + go.files,
    declarations: [...typescript.declarations, ...go.declarations],
    failures: [...typescript.failures, ...go.failures],
  };
}

/** Reads source bytes through git show. Empty requirements retain every structural occurrence,
 * including one whose members differ from the head's schemas. Workspace manifests preserve
 * the scanner's distinction between repository imports and external packages. */
export function declarationsAt(
  base: Base,
  paths: Iterable<string>,
  names: readonly string[]
): Declaration[] {
  const scratch = mkdtempSync(join(tmpdir(), "contracts-source-snapshot-"));
  const ref = base.ref ?? BASE_REF;
  try {
    const selected = new Set(paths);
    const listed = spawn(["git", "ls-tree", "-rz", "--name-only", base.commit], base.root);
    if (listed.exitCode !== 0)
      throw new Error(`git ls-tree ${ref} exited ${listed.exitCode}: ${listed.stderr}`);
    for (const file of listed.stdout.split("\0"))
      if (file === "package.json" || file.endsWith("/package.json")) selected.add(file);
    const files: string[] = [];
    for (const path of selected) {
      const text = baseText(base, path);
      if (text === undefined) continue;
      mkdirSync(dirname(join(scratch, path)), { recursive: true });
      writeFileSync(join(scratch, path), text);
      files.push(path);
    }
    const found = scanDeclarations(scratch, files, { names, requirements: [[]] });
    if (found.failures.length > 0)
      throw new Error(
        found.failures.map((failure) => `${ref}:${failure.path}: ${failure.message}`).join("\n")
      );
    return found.declarations;
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}
