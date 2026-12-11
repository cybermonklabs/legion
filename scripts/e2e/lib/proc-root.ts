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

// A proc root of a test's own processes, for code under test that reads `${proc_root:-/proc}`
// (procs_naming and so the run's sweep, listening_holders and refuse_leftovers): a directory holding
// a link to the real /proc/<pid> of each process the test names, so that code reads those processes'
// own files and
// signals their real pids, and its work is the test's processes rather than the host's. A harness
// shell makes the same root for itself with one `ln -s` an entry.
// unrealReader adds an entry at pid_max + 1 with a FIFO command line and answers whether a walk
// read it, for lib/claude-backend-app-secrets.test.ts.

/** A fresh proc root under `dir`: a link to /proc/<pid> for each of `pids` still running. */
export function procRootOf(dir: string, pids: readonly number[]): string {
  const root = mkdtempSync(join(dir, "proc-"));
  for (const pid of new Set(pids)) {
    if (existsSync(`/proc/${pid}`)) symlinkSync(`/proc/${pid}`, join(root, String(pid)));
  }
  return root;
}

/** A pid no /proc can hold, the kernel's pid_max plus one, made an entry of `root` with an empty
 *  `environ` file and empty `fd` and `cwd` directories. */
function unrealPid(root: string): string {
  const unreal = String(Number(readFileSync("/proc/sys/kernel/pid_max", "utf8")) + 1);
  const entry = join(root, unreal);
  mkdirSync(entry);
  writeFileSync(join(entry, "environ"), "");
  mkdirSync(join(entry, "fd"));
  mkdirSync(join(entry, "cwd"));
  return unreal;
}

/** An entry of `root` at an unreal pid (`unrealPid`), in this process's pid namespace, whose
 *  command line is a FIFO, and the answer to whether anything read it. A writer waits for a reader
 *  to open the FIFO, then marks it read while holding it open, before writing: EOF means the mark
 *  exists. A walk of the host's /proc never opens it and leaves no mark: the row fails rather than
 *  only slowing. The writer is killed when the row ends. */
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
