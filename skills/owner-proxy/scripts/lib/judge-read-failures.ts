import { createHash, randomUUID } from "node:crypto";
import { constants, existsSync } from "node:fs";
import { lstat, mkdir, open, rename, rm } from "node:fs/promises";
import { homedir } from "node:os";
import { dirname, join } from "node:path";
import type { ProxyConfig } from "./config.ts";
import { acquireExclusiveFlock } from "./file-flock.ts";
import type { RequestBinding } from "./request-binding.ts";
import { timestampMicros } from "./timestamp.ts";

const retryWindowMs = 30 * 60_000;

type ReadConfig = Pick<ProxyConfig, "path" | "owner">;
type ReadRequest = RequestBinding & { revision_arrived?: string };
type ReadFailure = { first_failure_at: string; last_failure_at: string };
type ReadSource = "Dispatch" | "GitHub";

export class UnreadableJudgeFact extends Error {}

export class JudgeReadHttpAnswer extends UnreadableJudgeFact {
  constructor(
    readonly read: string,
    readonly status: 404 | 410,
    readonly source: ReadSource = "Dispatch"
  ) {
    super(`${source} answered ${status} for ${read}`);
  }
}

export class JudgeReadHttpFailure extends Error {
  constructor(
    read: string,
    readonly status: number,
    readonly source: ReadSource = "Dispatch"
  ) {
    super(`${source} answered ${status} for ${read}`);
  }
}

export function requireJudgeReadAnswer(
  path: string,
  answer: { status: number; body: unknown },
  source: ReadSource
): unknown {
  if (answer.status === 404 || answer.status === 410)
    throw new JudgeReadHttpAnswer(path, answer.status, source);
  if (answer.status < 200 || answer.status >= 300)
    throw new JudgeReadHttpFailure(path, answer.status, source);
  return answer.body;
}

export function requireDispatchReadAnswer(
  path: string,
  answer: { status: number; body: unknown }
): unknown {
  return requireJudgeReadAnswer(path, answer, "Dispatch");
}

export class PersistentJudgeReadFailure extends Error {
  constructor(
    readonly read: string,
    readonly firstFailureAt: string,
    readonly lastFailureAt: string,
    readonly status?: number,
    readonly source: ReadSource = "Dispatch"
  ) {
    super(
      `The required read ${read} has failed since ${firstFailureAt}, most recently at ${lastFailureAt}.` +
        (status === undefined ? "" : ` ${source} answered ${status}.`)
    );
  }
}

export function isUnreadableJudgeRead(
  error: unknown
): error is UnreadableJudgeFact | PersistentJudgeReadFailure {
  return error instanceof UnreadableJudgeFact || error instanceof PersistentJudgeReadFailure;
}

function failurePath(config: ReadConfig, work: ReadRequest, read: string): string {
  const identity = [
    config.path,
    config.owner.email.toLowerCase(),
    config.owner.github?.toLowerCase(),
    process.env.DISPATCH_URL?.trim(),
    work.kind,
    work.item,
    work.project,
    work.revision,
    timestampMicros(work.revision_arrived ?? work.arrived)?.toString(),
    work.request_seq,
    read,
  ];
  const canonical = JSON.stringify(identity, (_key, value: unknown) =>
    value && typeof value === "object" && !Array.isArray(value)
      ? Object.fromEntries(Object.entries(value).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)))
      : value
  );
  const digest = createHash("sha256").update(canonical).digest("hex");
  const state = process.env.XDG_STATE_HOME || join(homedir(), ".local", "state");
  return join(state, "legion", "owner-proxy", "judge-reads", `${digest}.json`);
}

async function firstSavedFailure(path: string): Promise<string | undefined> {
  const file = await open(
    path,
    constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK
  ).catch((error: NodeJS.ErrnoException) => {
    if (error.code !== "ENOENT") throw error;
  });
  if (!file) return undefined;
  try {
    const stat = await file.stat();
    if (!stat.isFile() || stat.uid !== process.getuid?.() || stat.nlink !== 1 || stat.mode & 0o077)
      throw new Error(`Unsafe owner proxy judge read history: ${path}`);
    const value = JSON.parse(await file.readFile("utf8"));
    if (
      Number.isFinite(Date.parse(value?.first_failure_at)) &&
      Number.isFinite(Date.parse(value?.last_failure_at))
    ) {
      return value.first_failure_at;
    }
    return undefined;
  } catch (error) {
    if (!(error instanceof SyntaxError)) throw error;
    return undefined;
  } finally {
    await file.close();
  }
}

async function syncReadDirectory(path: string): Promise<void> {
  const directory = await open(dirname(path), "r");
  try {
    await directory.sync();
  } finally {
    await directory.close();
  }
}

async function saveFailure(path: string, read: string, outcome: ReadFailure): Promise<void> {
  const temporary = `${path}.${randomUUID()}.new`;
  const file = await open(temporary, "wx", 0o600);
  try {
    await file.writeFile(`${JSON.stringify({ read, ...outcome })}\n`);
    await file.sync();
    await file.close();
    await rename(temporary, path);
    await syncReadDirectory(path);
  } finally {
    await file.close();
    await rm(temporary, { force: true });
  }
}

async function withReadHistory<T>(path: string, run: () => Promise<T>): Promise<T> {
  const directory = dirname(path);
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const parent = await lstat(directory);
  if (!parent.isDirectory() || parent.uid !== process.getuid?.() || parent.mode & 0o077)
    throw new Error(`Unsafe owner proxy judge read directory: ${directory}`);
  const lock = await open(
    `${path}.lock`,
    constants.O_RDONLY | constants.O_CREAT | constants.O_NOFOLLOW | constants.O_NONBLOCK,
    0o600
  );
  try {
    const stat = await lock.stat();
    if (!stat.isFile() || stat.uid !== parent.uid || stat.nlink !== 1 || stat.mode & 0o077)
      throw new Error(`Unsafe owner proxy judge read lock: ${path}`);
    if (!(await acquireExclusiveFlock(lock.fd, 5_000)))
      throw new Error(`Cannot lock owner proxy judge read history: ${path}`);
    return await run();
  } finally {
    await lock.close();
  }
}

async function clearFailure(path: string): Promise<void> {
  if (!existsSync(path)) return;
  await rm(path);
  await syncReadDirectory(path);
}

export async function withJudgeRead<T>(
  config: ReadConfig,
  work: ReadRequest,
  read: string,
  run: () => Promise<T>,
  now: () => Date = () => new Date(),
  isReadFailure: (error: unknown) => boolean = () => true
): Promise<T> {
  const path = failurePath(config, work, read);
  return withReadHistory(path, async () => {
    let value: T;
    try {
      value = await run();
    } catch (error) {
      if (error instanceof UnreadableJudgeFact) {
        await clearFailure(path);
        throw error;
      }
      if (!isReadFailure(error)) throw error;
      const lastFailureAt = now().toISOString();
      const firstFailureAt = (await firstSavedFailure(path)) ?? lastFailureAt;
      await saveFailure(path, read, {
        first_failure_at: firstFailureAt,
        last_failure_at: lastFailureAt,
      });
      if (Date.parse(lastFailureAt) - Date.parse(firstFailureAt) >= retryWindowMs) {
        const http = error instanceof JudgeReadHttpFailure ? error : undefined;
        throw new PersistentJudgeReadFailure(
          read,
          firstFailureAt,
          lastFailureAt,
          http?.status,
          http?.source
        );
      }
      throw error;
    }
    await clearFailure(path);
    return value;
  });
}
