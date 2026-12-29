import { randomUUID } from "node:crypto";
import { readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { join, resolve } from "node:path";

function locationPath(configPath?: string): string {
  const config =
    configPath ??
    join(process.env.XDG_CONFIG_HOME || join(homedir(), ".config"), "legion", "owner-proxy.yaml");
  return `${resolve(config)}.ledger-location`;
}

export function writeLedgerLocation(configPath: string, ledger: string): void {
  const path = locationPath(configPath);
  const pending = `${path}.${randomUUID()}`;
  const ref = ledger.startsWith("dispatch://") ? ledger : resolve(ledger);
  writeFileSync(pending, JSON.stringify(ref), { flag: "wx", mode: 0o600 });
  try {
    renameSync(pending, path);
  } finally {
    rmSync(pending, { force: true });
  }
}

export function readLedgerLocation(configPath?: string): string | undefined {
  const path = locationPath(configPath);
  let text: string;
  try {
    text = readFileSync(path, "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined;
    throw error;
  }
  const ledger: unknown = JSON.parse(text);
  if (typeof ledger !== "string" || ledger.length === 0) {
    throw new Error(`No ledger reference in ${path}`);
  }
  return ledger;
}
