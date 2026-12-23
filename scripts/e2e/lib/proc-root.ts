import { onTestFinished } from "bun:test";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";

export function procRootOf(dir: string, pids: readonly number[]): string {
  const root = mkdtempSync(join(dir, "proc-"));
  for (const pid of new Set(pids)) {
    if (existsSync(`/proc/${pid}`)) symlinkSync(`/proc/${pid}`, join(root, String(pid)));
  }
  return root;
}

function unrealPid(root: string): string {
  const unreal = String(Number(readFileSync("/proc/sys/kernel/pid_max", "utf8")) + 1);
  const entry = join(root, unreal);
  mkdirSync(entry);
  writeFileSync(join(entry, "environ"), "");
  mkdirSync(join(entry, "fd"));
  mkdirSync(join(entry, "cwd"));
  return unreal;
}

export function unrealReader(root: string): () => boolean {
  const pid = unrealPid(root);
  const unreal = join(root, pid);
  mkdirSync(join(unreal, "ns"));
  symlinkSync("/proc/self/ns/pid", join(unreal, "ns", "pid"));
  const read = `${root}.read-${pid}`;
  const made = Bun.spawnSync(["mkfifo", join(unreal, "cmdline")]);
  if (made.exitCode !== 0) throw new Error(`mkfifo: ${made.stderr.toString()}`);
  const writer = Bun.spawn(
    [
      "sh",
      "-c",
      'exec 3>"$1" && : >"$2" && printf "unreal\\0" >&3',
      "unreal",
      join(unreal, "cmdline"),
      read,
    ],
    {
      stdout: "ignore",
      stderr: "ignore",
    }
  );
  onTestFinished(() => writer.kill("SIGKILL"));
  return () => existsSync(read);
}
