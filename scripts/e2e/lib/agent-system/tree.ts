// The processes below one of harness.ts's reapers (reaper.ts), and how to end them. A PID alone
// can name another process once its own has ended, so each process is named by its PID and its
// start time, and each signal goes through a pidfd that was opened and then checked against that
// start time.
import { dlopen, FFIType, read } from "bun:ffi";
import { readFileSync } from "node:fs";
import { readdir, readFile, readlink } from "node:fs/promises";
import { basename, join } from "node:path";

export const statFields = (stat: string) => stat.slice(stat.lastIndexOf(")") + 2).split(" ");

/** A process as one read of /proc saw it. Its start time (clock ticks after boot) tells it apart
 * from a later process that gets the same PID. */
export type Seen = { pid: number; start: string };

function statOf(pid: number, proc = "/proc"): string[] | undefined {
  try {
    return statFields(readFileSync(join(proc, `${pid}`, "stat"), "utf8"));
  } catch {
    return undefined;
  }
}

export function startedAt(pid: number): number | undefined {
  const start = statOf(pid)?.[19];
  return start === undefined ? undefined : Number(start);
}

/** Whether the process still runs: its PID names the same process, and it is not a zombie. A bare
 * PID is taken as any process under that PID. */
export function runs(process: number | Seen): boolean {
  const seen = typeof process === "number" ? { pid: process, start: undefined } : process;
  const fields = statOf(seen.pid);
  if (!fields || fields[0] === "Z") return false;
  return seen.start === undefined || fields[19] === seen.start;
}

/** Every live process below `root`. Each reaper is a child subreaper, so a process that its
 * command left behind stays below it whatever session, environment or directory it moved to. */
export async function descendants(root: number, proc = "/proc"): Promise<Seen[]> {
  const parents = new Map<number, { parent: number; start: string }>();
  for (const name of await readdir(proc)) {
    if (!/^\d+$/.test(name)) continue;
    const stat = await readFile(join(proc, name, "stat"), "utf8").catch(() => "");
    if (!stat) continue;
    const fields = statFields(stat);
    if (fields[0] !== "Z")
      parents.set(Number(name), { parent: Number(fields[1]), start: fields[19] ?? "" });
  }
  const below: Seen[] = [];
  for (const [pid, { start }] of parents) {
    const seen = new Set<number>();
    for (let at = parents.get(pid)?.parent; at !== undefined && !seen.has(at); ) {
      if (at === root) {
        below.push({ pid, start });
        break;
      }
      seen.add(at);
      at = parents.get(at)?.parent;
    }
  }
  return below;
}

const pidfdOpen = 434;
const pidfdSendSignal = 424;
const noSyscall = 38;
const sigkill = 9;

type Libc = {
  syscall: (...args: number[]) => number;
  close: (fd: number) => number;
  __errno_location: () => number;
};
let libc: Libc | null | undefined;

function loadLibc(): Libc | null {
  if (libc !== undefined) return libc;
  try {
    const { symbols } = dlopen("libc.so.6", {
      syscall: {
        args: [FFIType.i64, FFIType.i64, FFIType.i64, FFIType.i64, FFIType.i64],
        returns: FFIType.i64_fast,
      },
      close: { args: [FFIType.i32], returns: FFIType.i32 },
      __errno_location: { args: [], returns: FFIType.ptr },
    });
    libc = symbols as unknown as Libc;
  } catch {
    libc = null;
  }
  return libc;
}

const errno = (c: Libc) => read.i32(c.__errno_location() as never, 0);

/** A stable handle on one process, or why there is none. `gone`: the process has ended, or its PID
 * names another process now. `no pidfd`: this kernel or libc gives no pidfd. */
export type Handle =
  | { seen: Seen; kill(): boolean; close(): void }
  | { gone: true }
  | { noPidfd: string };

/** Opens a pidfd on `seen.pid`, then checks that the process the pidfd names started when `seen`
 * says. Once that holds, a signal through the handle reaches that process or none, even if it
 * ends and its PID is given to another process in between. */
export function handleOf(seen: Seen): Handle {
  const c = loadLibc();
  if (!c) return { noPidfd: "libc.so.6 cannot be loaded" };
  const fd = c.syscall(pidfdOpen, seen.pid, 0, 0, 0);
  if (fd < 0) {
    const code = errno(c);
    return code === noSyscall ? { noPidfd: "pidfd_open is not implemented" } : { gone: true };
  }
  if (!runs(seen)) {
    c.close(fd);
    return { gone: true };
  }
  let open = true;
  return {
    seen,
    kill: () => open && c.syscall(pidfdSendSignal, fd, sigkill, 0, 0) === 0,
    close: () => {
      if (open) c.close(fd);
      open = false;
    },
  };
}

export type Killed = Seen & { exe: string };
export type TreeEnd = {
  /** Each process that was below `root` and that this call killed. */
  killed: Killed[];
  /** Those of `killed` that still ran when the wait ended. */
  alive: Killed[];
  /** Set when there was no pidfd, so that the signals went by PID after the start-time check. */
  byPid?: string;
};

/** Kills every process below `root`, each through a checked handle, and waits up to `waitMs` until
 * each has ended. It reads the tree again after each round of signals, so that a process that
 * forked while the round ran is found as well. */
export async function killTree(root: number, waitMs = 2_000, proc = "/proc"): Promise<TreeEnd> {
  const killed = new Map<number, Killed>();
  const handles: { close(): void }[] = [];
  let byPid: string | undefined;
  try {
    for (let round = 0; round < 20; round++) {
      const fresh = (await descendants(root, proc)).filter(
        ({ pid, start }) => killed.get(pid)?.start !== start
      );
      if (!fresh.length) break;
      for (const seen of fresh) {
        const exe =
          basename(await readlink(join(proc, `${seen.pid}`, "exe")).catch(() => "")) || "?";
        const handle = handleOf(seen);
        if ("gone" in handle) continue;
        if ("noPidfd" in handle) {
          byPid = handle.noPidfd;
          if (!runs(seen)) continue;
          try {
            process.kill(seen.pid, "SIGKILL");
          } catch {}
        } else {
          handles.push(handle);
          handle.kill();
        }
        killed.set(seen.pid, { ...seen, exe });
      }
    }
    const all = [...killed.values()];
    for (const until = Date.now() + waitMs; Date.now() < until; await Bun.sleep(25))
      if (!all.some(runs)) break;
    return { killed: all, alive: all.filter(runs), ...(byPid ? { byPid } : {}) };
  } finally {
    for (const handle of handles) handle.close();
  }
}
