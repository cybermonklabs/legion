import { constants } from "node:fs";
import { type FileHandle, lstat, mkdir, open } from "node:fs/promises";
import { homedir } from "node:os";
import { dirname, join } from "node:path";
import { credentialEnv } from "./act-request.ts";
import { asObject } from "./json.ts";

export function runReportPath(): string {
  const state = process.env.XDG_STATE_HOME || join(homedir(), ".local", "state");
  return join(state, "legion", "owner-proxy", "reports.jsonl");
}

async function withRunReport<T>(
  readable: boolean,
  use: (file: FileHandle) => Promise<T>,
  path = runReportPath(),
  lockWaitSeconds = 5
) {
  const directory = dirname(path);
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const parent = await lstat(directory);
  if (!parent.isDirectory() || parent.uid !== process.getuid?.() || parent.mode & 0o022) {
    throw new Error(`Unsafe owner proxy report directory: ${directory}`);
  }
  const file = await open(
    path,
    (readable ? constants.O_RDWR : constants.O_WRONLY) |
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
    const env = { ...process.env };
    delete env[credentialEnv];
    const lock = Bun.spawn(["flock", "--exclusive", "--wait", String(lockWaitSeconds), "0"], {
      env,
      stdin: file.fd,
      stdout: "ignore",
      stderr: "ignore",
    });
    if ((await lock.exited) !== 0) throw new Error(`Cannot lock owner proxy report file: ${path}`);
    return await use(file);
  } finally {
    await file.close();
  }
}

async function readReportText(file: FileHandle): Promise<string> {
  const contents = await file.readFile();
  const end = contents.lastIndexOf(10) + 1;
  if (end === contents.length) return contents.toString("utf8");
  try {
    JSON.parse(contents.subarray(end).toString("utf8"));
  } catch (error) {
    if (!(error instanceof SyntaxError)) throw error;
    await file.truncate(end);
    await file.writeFile(
      `${JSON.stringify({
        type: "report_tail_recovered",
        at: new Date().toISOString(),
        discarded_bytes: contents.length - end,
      })}\n`
    );
    await file.sync();
    return contents.subarray(0, end).toString("utf8");
  }
  await file.writeFile("\n");
  await file.sync();
  return contents.toString("utf8");
}

async function readReportRows(file: FileHandle) {
  return (await readReportText(file))
    .split("\n")
    .filter(Boolean)
    .map((line) => asObject(JSON.parse(line)));
}

export async function appendRunReport(record: Record<string, unknown>): Promise<void> {
  await withRunReport(true, async (file) => {
    const { size } = await file.stat();
    if (size > 0) {
      const last = Buffer.alloc(1);
      await file.read(last, 0, 1, size - 1);
      if (last[0] !== 10) await readReportText(file);
    }
    await file.writeFile(`${JSON.stringify(record)}\n`);
  });
}

export async function appendActRunReport(
  key: string,
  record: Record<string, unknown>
): Promise<void> {
  await withRunReport(true, async (file) => {
    if ((await readReportRows(file)).some((row) => row?.key === key && row.type === record.type))
      return;
    await file.writeFile(`${JSON.stringify({ ...record, key })}\n`);
    await file.sync();
  });
}
