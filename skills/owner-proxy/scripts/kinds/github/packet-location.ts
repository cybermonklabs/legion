import { createHash } from "node:crypto";
import { constants } from "node:fs";
import { lstat, mkdir, open } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";
import type { ProxyConfig } from "../../lib/config.ts";
import { acquireExclusiveFlock } from "../../lib/file-flock.ts";
import { stableRevision } from "../../lib/wake-state.ts";
import type { WorkItem } from "../registry.ts";

export function packetDigest(value: string): string {
  return createHash("sha256").update(value).digest("hex");
}

export async function packetLocation(work: WorkItem, config: ProxyConfig, ledger: string) {
  const subject = packetDigest(
    JSON.stringify([
      config.path,
      ledger,
      config.owner.github.toLowerCase(),
      config.owner.email.toLowerCase(),
      work.kind,
      work.project,
      work.item,
    ])
  );
  const key = packetDigest(
    JSON.stringify([2, subject, config.changed_at, stableRevision(work.revision)])
  );
  const state = process.env.XDG_STATE_HOME || join(homedir(), ".local", "state");
  const root = join(state, "legion", "owner-proxy", "github-packets");
  await mkdir(root, { recursive: true, mode: 0o700 });
  const stat = await lstat(root);
  if (!stat.isDirectory() || stat.uid !== process.getuid?.() || stat.mode & 0o077)
    throw new Error("Unsafe owner proxy GitHub packet state directory");
  return { directory: join(root, subject), key };
}

export async function withPacketLock<T>(path: string, prepare: () => Promise<T>): Promise<T> {
  const lock = await open(path, constants.O_CREAT | constants.O_RDWR | constants.O_NOFOLLOW, 0o600);
  try {
    const stat = await lock.stat();
    if (!stat.isFile() || stat.uid !== process.getuid?.() || stat.nlink !== 1)
      throw new Error("Unsafe owner proxy GitHub packet lock");
    if (!(await acquireExclusiveFlock(lock.fd, 0)))
      throw new Error("Another process is preparing this GitHub packet");
    return await prepare();
  } finally {
    await lock.close();
  }
}
