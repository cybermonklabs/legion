import { createHash, randomUUID } from "node:crypto";
import {
  closeSync,
  constants,
  fstatSync,
  fsyncSync,
  lstatSync,
  mkdirSync,
  openSync,
  readdirSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { dirname, join } from "node:path";
import type { SourceReadObservation, SourceResult } from "../kinds/registry.ts";
import type { ProxyConfig } from "./config.ts";
import { asObject } from "./json.ts";
import { normalizeLedgerRef } from "./ledger.ts";
import { runReportPath } from "./run-report-file.ts";
import { checkWakeDeadline } from "./wake-deadline.ts";
import { sourceTime } from "./wake-source-inputs.ts";
import type { Discovery } from "./wake-state.ts";

export type SourceReadPath = Exclude<Discovery, "event">;

export interface SourceRead {
  result: SourceResult;
  at: string;
  startedAt: string;
  requests?: readonly SourceReadObservation[];
  invalidItems?: true;
}

export interface SourceReadReceipt extends SourceRead {
  id: string;
  kind: string;
  path: SourceReadPath;
  wakeAt: string;
}

const receiptFile = /^[0-9a-f-]{36}\.json$/;
const temporaryFile = /^[0-9a-f-]{36}\.pending$/;
const abandonedAfterMs = 10 * 60_000;

function decodeRead(value: Record<string, unknown>, id: string, kind: string): SourceReadReceipt {
  const { path, wakeAt, at, startedAt, invalidItems, requests } = value;
  const result = asObject(value.result);
  if (
    value.id !== id ||
    (path !== "waiting_read" && path !== "reconcile" && path !== "gap") ||
    !sourceTime(wakeAt) ||
    !sourceTime(at) ||
    !sourceTime(startedAt) ||
    (invalidItems !== undefined && invalidItems !== true) ||
    !result ||
    (result.ok === true
      ? !Array.isArray(result.items) ||
        typeof result.count !== "number" ||
        !Number.isSafeInteger(result.count) ||
        result.count < result.items.length
      : result.ok !== false || typeof result.error !== "string")
  ) {
    throw new Error("Invalid source receipt");
  }
  const validRequests: SourceReadObservation[] = [];
  for (const request of Array.isArray(requests) ? requests : []) {
    const fields = asObject(request);
    if (
      fields &&
      typeof fields.request === "string" &&
      (fields.item === undefined || typeof fields.item === "string") &&
      (fields.error === undefined || typeof fields.error === "string")
    ) {
      validRequests.push({ request: fields.request, item: fields.item, error: fields.error });
    }
  }
  return {
    id,
    kind,
    path,
    wakeAt,
    at,
    startedAt,
    invalidItems,
    result: result as SourceResult,
    ...(validRequests.length && { requests: validRequests }),
  };
}

function receiptContents(path: string): unknown {
  const file = openSync(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
  try {
    const stat = fstatSync(file);
    if (!stat.isFile() || stat.uid !== process.getuid?.() || stat.mode & 0o077 || stat.nlink !== 1)
      throw new Error("Unsafe source receipt");
    return JSON.parse(readFileSync(file, "utf8"));
  } finally {
    closeSync(file);
  }
}

export interface SourceReceiptIssue {
  id: string;
  kind?: string;
}

export class SourceReceiptStore {
  private readonly directory: string;

  constructor(config: ProxyConfig) {
    const identity = [
      config.path,
      config.owner.email.toLowerCase(),
      config.owner.github.toLowerCase(),
      normalizeLedgerRef(config.ledger),
      process.env.DISPATCH_URL ?? "",
      process.env.OWNER_PROXY_SHADOW_DISPATCH_ORIGIN ?? "",
    ];
    const namespace = createHash("sha256").update(JSON.stringify(identity)).digest("hex");
    this.directory = join(dirname(runReportPath()), "source-receipts", namespace);
  }

  pending(completed: ReadonlySet<unknown>, kinds: ReadonlySet<string>) {
    const receipts: SourceReadReceipt[] = [];
    const issues: SourceReceiptIssue[] = [];
    let files: string[];
    try {
      this.checkDirectory();
      files = readdirSync(this.directory);
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "ENOENT")
        issues.push({ id: this.directoryKey });
      return { receipts, issues };
    }
    const now = Date.now();
    for (const name of files) {
      checkWakeDeadline();
      const path = join(this.directory, name);
      const id = name.slice(0, -5);
      let kind: string | undefined;
      try {
        if (temporaryFile.test(name)) {
          const stat = lstatSync(path);
          if (
            stat.isFile() &&
            stat.uid === process.getuid?.() &&
            now - stat.mtimeMs > abandonedAfterMs
          )
            rmSync(path, { force: true });
          continue;
        }
        if (!receiptFile.test(name)) continue;
        const value = asObject(receiptContents(path));
        if (!value || typeof value.kind !== "string" || !value.kind.trim())
          throw new Error("Invalid source receipt kind");
        if (!kinds.has(value.kind)) continue;
        kind = value.kind;
        const receipt = decodeRead(value, id, kind);
        if (completed.has(id)) rmSync(path, { force: true });
        else receipts.push(receipt);
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code !== "ENOENT") issues.push({ id, kind });
      }
    }
    return { receipts, issues };
  }

  save(read: Omit<SourceReadReceipt, "id">): string {
    checkWakeDeadline();
    mkdirSync(this.directory, { recursive: true, mode: 0o700 });
    this.checkDirectory();
    const id = randomUUID();
    const pending = join(this.directory, `${id}.pending`);
    const receipt = { ...read, id };
    const text = JSON.stringify(receipt);
    try {
      const file = openSync(pending, "wx", 0o600);
      try {
        writeFileSync(file, text);
        fsyncSync(file);
      } finally {
        closeSync(file);
      }
      renameSync(pending, join(this.directory, `${id}.json`));
      const directory = openSync(this.directory, "r");
      try {
        fsyncSync(directory);
      } finally {
        closeSync(directory);
      }
    } finally {
      rmSync(pending, { force: true });
    }
    return id;
  }

  private get directoryKey() {
    return createHash("sha256").update(this.directory).digest("hex");
  }

  private checkDirectory() {
    const stat = lstatSync(this.directory);
    if (!stat.isDirectory() || stat.uid !== process.getuid?.() || stat.mode & 0o077) {
      throw new Error(`Unsafe owner proxy source receipt directory: ${this.directory}`);
    }
  }
}
