import { createHash, randomUUID } from "node:crypto";
import { constants, existsSync } from "node:fs";
import { lstat, mkdir, open, rename, rm } from "node:fs/promises";
import { homedir } from "node:os";
import { dirname, join } from "node:path";
import type { ProxyConfig } from "./config.ts";
import type { RequestBinding } from "./request-binding.ts";
import { timestampMicros } from "./timestamp.ts";

const retryWindowMs = 30 * 60_000;

type ReadConfig = Pick<ProxyConfig, "path" | "owner">;
type ReadRequest = RequestBinding & { revision_arrived?: string };
type ReadOutcome = { answered_at: string } | { first_failure_at: string; last_failure_at: string };

export class PersistentJudgeReadFailure extends Error {
  constructor(
    readonly read: string,
    readonly firstFailureAt: string,
    readonly lastFailureAt: string
  ) {
    super(
      `The required read ${read} has failed since ${firstFailureAt}, most recently at ${lastFailureAt}.`
    );
  }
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

async function previousOutcome(path: string): Promise<ReadOutcome | undefined> {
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
    if (Number.isFinite(Date.parse(value?.answered_at))) return { answered_at: value.answered_at };
    if (
      Number.isFinite(Date.parse(value?.first_failure_at)) &&
      Number.isFinite(Date.parse(value?.last_failure_at))
    ) {
      return { first_failure_at: value.first_failure_at, last_failure_at: value.last_failure_at };
    }
    return undefined;
  } catch (error) {
    if (!(error instanceof SyntaxError)) throw error;
    return undefined;
  } finally {
    await file.close();
  }
}

async function saveOutcome(path: string, read: string, outcome: ReadOutcome): Promise<void> {
  const temporary = `${path}.${randomUUID()}.new`;
  const file = await open(temporary, "wx", 0o600);
  try {
    await file.writeFile(`${JSON.stringify({ read, ...outcome })}\n`);
    await file.sync();
    await file.close();
    await rename(temporary, path);
    const directory = await open(dirname(path), "r");
    try {
      await directory.sync();
    } finally {
      await directory.close();
    }
  } finally {
    await file.close();
    await rm(temporary, { force: true });
  }
}

async function recordRead(path: string, read: string, at: string, answered: boolean) {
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
    const acquired = await Bun.spawn(["flock", "--exclusive", "--wait", "5", "0"], {
      stdin: lock.fd,
      stdout: "ignore",
      stderr: "ignore",
    }).exited;
    if (acquired !== 0) throw new Error(`Cannot lock owner proxy judge read history: ${path}`);
    const previous = await previousOutcome(path);
    if (answered) {
      if (previous && "first_failure_at" in previous && previous.last_failure_at <= at)
        await saveOutcome(path, read, { answered_at: at });
      return;
    }
    if (previous && "answered_at" in previous && previous.answered_at > at) return;
    const failed = previous && "first_failure_at" in previous ? previous : undefined;
    const first = failed && failed.first_failure_at < at ? failed.first_failure_at : at;
    const last = failed && failed.last_failure_at > at ? failed.last_failure_at : at;
    await saveOutcome(path, read, { first_failure_at: first, last_failure_at: last });
    return first;
  } finally {
    await lock.close();
  }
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
  let value: T;
  try {
    value = await run();
  } catch (error) {
    if (!isReadFailure(error)) throw error;
    const lastFailureAt = now().toISOString();
    const firstFailureAt = await recordRead(path, read, lastFailureAt, false);
    if (firstFailureAt && Date.parse(lastFailureAt) - Date.parse(firstFailureAt) >= retryWindowMs)
      throw new PersistentJudgeReadFailure(read, firstFailureAt, lastFailureAt);
    throw error;
  }
  if (existsSync(path)) await recordRead(path, read, now().toISOString(), true);
  return value;
}
