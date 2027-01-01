import { randomUUID } from "node:crypto";
import {
  closeSync,
  constants,
  existsSync,
  fsyncSync,
  openSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { open } from "node:fs/promises";
import { homedir } from "node:os";
import { dirname, join, resolve } from "node:path";
import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { acquireExclusiveFlock, acquireSharedFlock } from "./file-flock.ts";
import { asObject, field } from "./json.ts";
import { assertFailureReportDestination } from "./report-destination.ts";
import { appendRunReport } from "./run-report-file.ts";
import { checkWakeDeadline } from "./wake-deadline.ts";

function locationPath(configPath?: string): string {
  const config =
    configPath ??
    join(process.env.XDG_CONFIG_HOME || join(homedir(), ".config"), "legion", "owner-proxy.yaml");
  return `${resolve(config)}.ledger-location`;
}

export function ledgerRef(ref: string): string {
  return ref.startsWith("dispatch://") ? ref : resolve(ref);
}

export async function requireReportDestination(config: ProxyConfig): Promise<void> {
  const destination = config.report_to;
  try {
    assertFailureReportDestination(destination);
  } catch (error) {
    await appendRunReport({
      type: "destination_refused",
      owner: config.owner.github,
      destination,
      at: new Date().toISOString(),
      error: String(error),
    });
    throw error;
  }
}

export function requireCurrentLedger(config: ProxyConfig): string {
  const configured = ledgerRef(config.ledger);
  const active = readLedgerLocation(config.path);
  if (active && active !== configured)
    throw new Error(
      "The configured ledger changed. Use owner-proxy switch-ledger before resuming work"
    );
  return configured;
}

function syncPath(path: string): void {
  const fd = openSync(path, "r");
  try {
    fsyncSync(fd);
  } finally {
    closeSync(fd);
  }
}

export function writeLedgerLocation(configPath: string, ledger: string): void {
  const path = locationPath(configPath);
  const pending = `${path}.${randomUUID()}`;
  writeFileSync(pending, JSON.stringify(ledgerRef(ledger)), { flag: "wx", mode: 0o600 });
  try {
    syncPath(pending);
    renameSync(pending, path);
    syncPath(dirname(path));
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

export async function withLedgerLocationLock<T>(
  configPath: string | undefined,
  exclusive: boolean,
  action: () => T | Promise<T>
): Promise<T> {
  const path = locationPath(configPath);
  if (!existsSync(dirname(path))) return action();
  checkWakeDeadline();
  const flags = exclusive ? "a" : constants.O_RDONLY | constants.O_CREAT;
  const lock = await open(`${path}.lock`, flags, 0o600);
  try {
    const acquired = exclusive
      ? await acquireExclusiveFlock(lock.fd, 0)
      : await acquireSharedFlock(lock.fd, 5_000);
    if (!acquired)
      throw new Error("The ledger has an active writer or switch. Retry after it finishes");
    return await action();
  } finally {
    await lock.close();
  }
}

export function savedReportRoute(
  ref: string,
  receipt: ProxyEntry | undefined
): Pick<ProxyConfig, "ledger" | "owner"> & { report_to?: string } {
  const route = asObject(receipt?.report_route);
  const email = field(route?.owner, "email");
  const github = field(route?.owner, "github");
  if (typeof email !== "string" || typeof github !== "string")
    throw new Error("The prior start or switch has no report route");
  return {
    ledger: ref,
    owner: { email, github },
    report_to: typeof route?.report_to === "string" ? route.report_to : undefined,
  };
}
