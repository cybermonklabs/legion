import { randomUUID } from "node:crypto";
import {
  closeSync,
  existsSync,
  fsyncSync,
  openSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { homedir } from "node:os";
import { dirname, join, resolve } from "node:path";
import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import type { ReportConfig } from "./failure-report.ts";
import { asObject, field } from "./json.ts";
import { assertReportDestination } from "./report-destination.ts";
import { appendRunReport } from "./run-report-file.ts";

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
  try {
    assertReportDestination(config);
  } catch (error) {
    await appendRunReport({
      type: "destination_refused",
      owner: config.owner.github,
      destination: config.report_to ?? config.report_project,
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

async function withLock<T>(
  path: string,
  mode: string[],
  conflict: string,
  action: () => T | Promise<T>
): Promise<T> {
  if (!existsSync(dirname(path))) return action();
  const child = Bun.spawn(
    [
      "flock",
      ...mode,
      "--conflict-exit-code",
      "75",
      "--no-fork",
      path,
      "sh",
      "-c",
      "printf 'locked\\n' && exec cat >/dev/null",
    ],
    { stdin: "pipe", stdout: "pipe", stderr: "pipe" }
  );
  const ready = child.stdout.getReader();
  const error = new Response(child.stderr).text();
  try {
    if ((await ready.read()).done) {
      if ((await child.exited) === 75) throw new Error(conflict);
      throw new Error((await error).trim() || "Could not lock the owner proxy ledger location");
    }
    return await action();
  } finally {
    child.stdin.end();
    ready.releaseLock();
    await child.exited;
  }
}

export async function withLedgerLocationLock<T>(
  configPath: string | undefined,
  exclusive: boolean,
  action: () => T | Promise<T>
): Promise<T> {
  return withLock(
    `${locationPath(configPath)}.lock`,
    exclusive ? ["--exclusive", "--nonblock"] : ["--shared", "--wait", "5"],
    "The ledger has an active writer or switch. Retry after it finishes",
    action
  );
}

export async function withLifecycleLock<T>(
  configPath: string | undefined,
  action: () => T | Promise<T>
): Promise<T> {
  return withLock(
    `${locationPath(configPath)}.lifecycle.lock`,
    ["--exclusive", "--wait", "30"],
    "The owner proxy has another lifecycle command in progress. Retry after it finishes",
    action
  );
}

export function savedReportRoute(ref: string, receipt: ProxyEntry | undefined): ReportConfig {
  const route = asObject(receipt?.report_route);
  const email = field(route?.owner, "email");
  const github = field(route?.owner, "github");
  if (typeof email !== "string" || typeof github !== "string")
    throw new Error("The prior start or switch has no report route");
  return {
    ledger: ref,
    owner: { email, github },
    report_to: typeof route?.report_to === "string" ? route.report_to : undefined,
    report_project: typeof route?.report_project === "string" ? route.report_project : undefined,
  };
}
