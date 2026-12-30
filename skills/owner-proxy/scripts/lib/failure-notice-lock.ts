import { mkdir } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";

export async function withNoticeLock<T>(key: string, action: () => Promise<T>): Promise<T> {
  if (!/^[a-z_]+:[0-7][0-9A-HJKMNP-TV-Z]{25}$/.test(key)) {
    throw new Error("The terminal notice has no valid ledger key");
  }
  const state = process.env.XDG_STATE_HOME || join(homedir(), ".local", "state");
  const directory = join(state, "owner-proxy", "notice-locks");
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const child = Bun.spawn(
    [
      "flock",
      "--exclusive",
      "--wait",
      "90",
      "--no-fork",
      join(directory, `${key}.lock`),
      "sh",
      "-c",
      "printf 'locked\\n' && exec cat >/dev/null",
    ],
    { env: process.env, stdin: "pipe", stdout: "pipe", stderr: "pipe" }
  );
  const ready = child.stdout.getReader();
  const error = new Response(child.stderr).text();
  try {
    if ((await ready.read()).done)
      throw new Error((await error).trim() || "The notice lock stayed busy");
    return await action();
  } finally {
    child.stdin.end();
    ready.releaseLock();
    await child.exited;
  }
}
