import { constants } from "node:fs";
import { lstat, mkdir, open } from "node:fs/promises";
import { homedir } from "node:os";
import { dirname, join } from "node:path";
import { asObject } from "./json.ts";
import { withPrinciplesFileLock } from "./learning-file.ts";

export function runReportPath(): string {
  const state = process.env.XDG_STATE_HOME || join(homedir(), ".local", "state");
  return join(state, "legion", "owner-proxy", "reports.jsonl");
}

export function appendRunReport(record: Record<string, unknown>): Promise<void> {
  return writeRunReport(record);
}

export function appendRunReportOnce(
  record: { type: string; failure_key: string } & Record<string, unknown>
): Promise<void> {
  return writeRunReport(record, record);
}

async function writeRunReport(
  record: Record<string, unknown>,
  unique?: { type: string; failure_key: string }
): Promise<void> {
  const path = runReportPath();
  const directory = dirname(path);
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const parent = await lstat(directory);
  if (!parent.isDirectory() || parent.uid !== process.getuid?.() || parent.mode & 0o022) {
    throw new Error(`Unsafe owner proxy report directory: ${directory}`);
  }
  const file = await open(
    path,
    (unique ? constants.O_RDWR : constants.O_WRONLY) |
      constants.O_APPEND |
      constants.O_CREAT |
      constants.O_NOFOLLOW |
      constants.O_NONBLOCK,
    0o600
  );
  try {
    const stat = await file.stat();
    if (!stat.isFile() || stat.uid !== parent.uid || stat.nlink !== 1) {
      throw new Error(`Unsafe owner proxy report file: ${path}`);
    }
    if ((stat.mode & 0o777) !== 0o600) await file.chmod(0o600);
    if (!unique) {
      await file.writeFile(`${JSON.stringify(record)}\n`);
      return;
    }
    await withPrinciplesFileLock(path, async () => {
      const previous = await file.readFile("utf8");
      const lines = previous.split("\n");
      for (const [index, line] of lines.entries()) {
        let row: Record<string, unknown> | null;
        try {
          row = asObject(JSON.parse(line));
        } catch {
          continue;
        }
        if (row?.type === unique.type && row.failure_key === unique.failure_key) {
          if (index === lines.length - 1) {
            await file.writeFile("\n");
            await file.sync();
          }
          return;
        }
      }
      const prefix = previous && !previous.endsWith("\n") ? "\n" : "";
      await file.writeFile(`${prefix}${JSON.stringify(record)}\n`);
      await file.sync();
    });
  } finally {
    await file.close();
  }
}
