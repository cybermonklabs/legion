import { dlopen, FFIType, type Pointer, ptr } from "bun:ffi";
import { afterEach, expect, test } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import {
  closeSync,
  openSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  realpathSync,
  statSync,
  writeFileSync,
  writeSync,
} from "node:fs";
import { isAbsolute, join, resolve } from "node:path";
import { bunOptionsPath } from "@legion/pi-shared/test/omp-harness";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type {
  AfterObservation,
  Loader,
  Observation,
  ObservedValues,
} from "./launched-agent-observe";

// The launch envelope's names, descriptors and report packet, spelled out so that the rows check the
// preload and the reaper against the launch contract rather than against their own constants.
const MARKER = "LEGION_LAUNCHED_AGENT";
const ENDPOINT = "LEGION_LAUNCH_REPORT_FD";
const DATA = "LEGION_LAUNCH_DATA_FD";
const LEGACY_PARENT = "LEGION_NOT_DUMPABLE_PARENT";
const REPORT_FD = 3;
const DATA_FD = 4;
// A packet is the magic, a kind byte, three zero bytes and a little-endian int64 value.
const PACKET_MAGIC = "LGR\x01";
const PACKET_BYTES = 16;
const ARM = 2;
const PREPARE = 3;
const COMMIT = 4;
const REPORT_WINDOW_NS = 2_000_000_000n;
const FILLER = "FILL";

const notLinux = process.platform !== "linux";
// The installed reaper, by absolute path, as the image Job names it. The rows that start it are
// skipped when it is unset.
const reaper = process.env.LEGION_TEST_SUBREAPER;
const noReaper = notLinux || reaper === undefined;
const production = realpathSync(resolve(import.meta.dir, "../preload/not-dumpable.ts"));
const CAPTURE = realpathSync(join(import.meta.dir, "launched-agent-capture.ts"));
const SUBJECT = realpathSync(join(import.meta.dir, "launched-agent-subject.ts"));
const uid = process.getuid?.() ?? -1;
const root = temporaryDirectory("launch-preload");

// The subject is a shell that names its pid and holds on one line of stdin. The test reads the held
// process from /proc, then sends a marker or an empty line; the shell exports a marker it is sent and
// execs Bun in place, so the agent keeps the pid and start tick the test read, as the reaper's child
// does after its own commit.
const HELD_EXEC = `printf '{"stage":"held","pid":%s}\\n' "$$"
IFS= read -r marker || exit 97
if [ -n "$marker" ]; then ${MARKER}=$marker; export ${MARKER}; fi
exec "$1" "$2"`;

// A predecessor that carries its own marker starts the held subject and exits, so that the subject
// is a real adopted survivor whose environment holds the predecessor's marker.
const PREDECESSOR = `IFS= read -r marker || exit 97
${MARKER}=$marker; export ${MARKER}
exec 5<&0
/bin/sh -c "$3" survivor "$1" "$2" 0<&5 5<&- &
exit 0`;

// Runs its arguments as its traced child (PTRACE_TRACEME) and passes each stop's signal on.
const TRACER = `import ctypes, os, signal, sys
libc = ctypes.CDLL(None, use_errno=True)
libc.ptrace.argtypes = [ctypes.c_long, ctypes.c_long, ctypes.c_void_p, ctypes.c_void_p]
child = os.fork()
if child == 0:
    if libc.ptrace(0, 0, None, None) != 0:
        os._exit(120)
    os.execv(sys.argv[1], sys.argv[1:])
while True:
    _, status = os.waitpid(child, 0)
    if os.WIFEXITED(status):
        sys.exit(os.WEXITSTATUS(status))
    if os.WIFSIGNALED(status):
        sys.exit(128 + os.WTERMSIG(status))
    stop = os.WSTOPSIG(status)
    libc.ptrace(7, child, None, None if stop == signal.SIGTRAP else stop)
`;

type Cleanup = Array<() => void | Promise<void>>;
const cleanup: Cleanup = [];
afterEach(async () => {
  const failures: unknown[] = [];
  for (const step of cleanup.splice(0).reverse()) {
    try {
      await step();
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length > 0) throw failures[0];
});

interface Libc {
  socketpair(domain: number, type: number, protocol: number, fds: Pointer): number;
  pipe2(fds: Pointer, flags: number): number;
  send(fd: number, buffer: Pointer, length: number, flags: number): number;
  recv(fd: number, buffer: Pointer, length: number, flags: number): number;
  clock_gettime(clock: number, time: Pointer): number;
  close(fd: number): number;
}
let libcSymbols: Libc | undefined;
function libc(): Libc {
  libcSymbols ??= dlopen("libc.so.6", {
    socketpair: {
      args: [FFIType.i32, FFIType.i32, FFIType.i32, FFIType.ptr],
      returns: FFIType.i32,
    },
    pipe2: { args: [FFIType.ptr, FFIType.i32], returns: FFIType.i32 },
    send: { args: [FFIType.i32, FFIType.ptr, FFIType.u64, FFIType.i32], returns: FFIType.i32 },
    recv: { args: [FFIType.i32, FFIType.ptr, FFIType.u64, FFIType.i32], returns: FFIType.i32 },
    clock_gettime: { args: [FFIType.i32, FFIType.ptr], returns: FFIType.i32 },
    close: { args: [FFIType.i32], returns: FFIType.i32 },
  }).symbols;
  return libcSymbols;
}

const CLOSE_ON_EXEC = 0o2000000;
const MSG_DONTWAIT = 0x40;
const MSG_NOSIGNAL = 0x4000;

/** A SOCK_SEQPACKET pair like the launch report's; both ends close on exec in this process. */
function reportSocketPair(): [number, number] {
  const fds = new Int32Array(2);
  const AF_UNIX = 1;
  const SOCK_SEQPACKET = 5;
  if (libc().socketpair(AF_UNIX, SOCK_SEQPACKET | CLOSE_ON_EXEC, 0, ptr(fds)) !== 0) {
    throw new Error("socketpair(AF_UNIX, SOCK_SEQPACKET) failed");
  }
  return [fds[0], fds[1]];
}

/**
 * The pipe that holds the subject. It is not Bun's stdin pipe, which Bun closes when its child
 * exits: an adopted subject outlives the predecessor this test started.
 */
function holdPipe(): [number, number] {
  const fds = new Int32Array(2);
  if (libc().pipe2(ptr(fds), CLOSE_ON_EXEC) !== 0) throw new Error("pipe2 failed");
  return [fds[0], fds[1]];
}

/** CLOCK_MONOTONIC, the clock of the reaper's arm packet and report window. */
function monotonicNow(): bigint {
  const time = new BigInt64Array(2);
  if (libc().clock_gettime(1, ptr(time)) !== 0)
    throw new Error("clock_gettime(CLOCK_MONOTONIC) failed");
  return time[0] * 1_000_000_000n + time[1];
}

interface Packet {
  readonly magic: string;
  readonly kind: number;
  readonly bytes: number;
  readonly value: bigint;
}

/**
 * Reads up to limit packets as the launcher's end of the report: those already queued, or with wait
 * the next one as it arrives (none at end of file).
 */
function receive(fd: number, { limit = Number.POSITIVE_INFINITY, wait = false } = {}): Packet[] {
  const packets: Packet[] = [];
  const buffer = new Uint8Array(64);
  while (packets.length < limit) {
    const bytes = libc().recv(fd, ptr(buffer), buffer.length, wait ? 0 : MSG_DONTWAIT);
    if (bytes <= 0) break;
    packets.push({
      magic: new TextDecoder().decode(buffer.subarray(0, 4)),
      kind: buffer[4],
      bytes,
      value: bytes >= PACKET_BYTES ? new DataView(buffer.buffer).getBigInt64(8, true) : -1n,
    });
  }
  return packets;
}

/** Queues filler packets on the reaper's end until the kernel refuses one; returns how many. */
function fillQueue(fd: number): number {
  const filler = new Uint8Array(PACKET_BYTES);
  filler.set(new TextEncoder().encode(FILLER));
  let queued = 0;
  while (libc().send(fd, ptr(filler), PACKET_BYTES, MSG_DONTWAIT | MSG_NOSIGNAL) === PACKET_BYTES) {
    queued += 1;
    if (queued > 1_000_000) throw new Error("the report socket never refused a packet");
  }
  return queued;
}

/** Launch data as the launcher frames it: a magic, length-prefixed NAME=VALUE entries, a zero. */
function encodeLaunchData(env: Readonly<Record<string, string>>): Buffer {
  const parts: Buffer[] = [Buffer.from("LGD\x01", "latin1")];
  for (const [name, value] of Object.entries(env)) {
    const entry = Buffer.from(`${name}=${value}`);
    const length = Buffer.alloc(4);
    length.writeUInt32LE(entry.length);
    parts.push(length, entry);
  }
  parts.push(Buffer.alloc(4));
  return Buffer.concat(parts);
}

interface ProcView {
  readonly pid: number;
  readonly parent: number;
  readonly tick: string;
}

/** Reads a live process's pid, parent and start tick from /proc, independently of the process. */
function procStat(pid: number): ProcView {
  const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
  const nameEnd = stat.lastIndexOf(") ");
  const fields = stat
    .slice(nameEnd + 2)
    .trim()
    .split(" ");
  return {
    pid: Number(stat.slice(0, stat.indexOf(" "))),
    parent: Number(fields[1]),
    tick: fields[19],
  };
}

function tracerOf(pid: number): string | undefined {
  const line = readFileSync(`/proc/${pid}/status`, "utf8")
    .split("\n")
    .find((entry) => entry.startsWith("TracerPid:"));
  return line?.split(/\s+/u)[1];
}

interface KernelView {
  /** The owner of /proc/<pid>/status: root once the process is not dumpable. */
  readonly statusOwner: number;
  readonly environ: Readonly<Record<string, string>> | "denied";
  readonly descriptors: Readonly<Record<string, string>> | "denied";
}

function denied(error: unknown): boolean {
  const code = (error as NodeJS.ErrnoException).code;
  return code === "EACCES" || code === "EPERM";
}

/** What this test can read of a live subject from /proc while the subject holds. */
function kernelView(pid: number): KernelView {
  let environ: KernelView["environ"];
  try {
    environ = Object.fromEntries(
      readFileSync(`/proc/${pid}/environ`, "utf8")
        .split("\0")
        .filter((entry) => entry !== "")
        .map((entry) => [entry.slice(0, entry.indexOf("=")), entry.slice(entry.indexOf("=") + 1)])
    );
  } catch (error) {
    if (!denied(error)) throw error;
    environ = "denied";
  }
  let descriptors: Record<string, string> | "denied";
  try {
    descriptors = {};
    for (const fd of readdirSync(`/proc/${pid}/fd`)) {
      descriptors[fd] = readlinkSync(`/proc/${pid}/fd/${fd}`);
    }
  } catch (error) {
    if (!denied(error)) throw error;
    descriptors = "denied";
  }
  return { statusOwner: statSync(`/proc/${pid}/status`).uid, environ, descriptors };
}

type NextLine = () => Promise<string | undefined>;

function lineReader(stream: ReadableStream<Uint8Array>): NextLine {
  const reader = stream.getReader();
  const decoder = new TextDecoder();
  let buffered = "";
  return async () => {
    for (;;) {
      const newline = buffered.indexOf("\n");
      if (newline !== -1) {
        const line = buffered.slice(0, newline);
        buffered = buffered.slice(newline + 1);
        return line;
      }
      const { value, done } = await reader.read();
      if (done) {
        const rest = buffered;
        buffered = "";
        return rest === "" ? undefined : rest;
      }
      buffered += decoder.decode(value, { stream: true });
    }
  };
}

async function record<T>(nextLine: NextLine, stage: string, stderr: Promise<string>): Promise<T> {
  const line = await nextLine();
  if (line === undefined) {
    throw new Error(`the subject ended before its ${stage} record; stderr:\n${await stderr}`);
  }
  const parsed = JSON.parse(line) as { stage?: string };
  if (parsed.stage !== stage) throw new Error(`expected the ${stage} record, read ${line}`);
  return parsed as T;
}

interface LiveSibling {
  readonly pid: number;
  readonly tick: string;
}

/** Another live process, held for the whole row, whose PID a marker or parent variable can name. */
function liveSibling(): LiveSibling {
  const sibling = Bun.spawn(["/bin/sh", "-c", "read held"], {
    stdin: "pipe",
    stdout: "ignore",
    stderr: "ignore",
  });
  cleanup.push(async () => {
    sibling.kill();
    await sibling.exited;
  });
  return { pid: sibling.pid, tick: procStat(sibling.pid).tick };
}

/**
 * How the gated rows start the new reaper: a valid report; one whose commit the launcher's end then
 * rejects; a report that times out because the reaper is stopped between its arm and its prepare; a
 * traced reaper; a report end whose peer is closed; a queue that refuses the arm; and a queue that
 * takes the arm and refuses the prepare.
 */
type ReaperMode =
  | "valid"
  | "rejected-commit"
  | "timeout"
  | "traced"
  | "closed"
  | "full"
  | "full-after-arm";

const BEFORE_PREPARE = "    if report is not None:\n        report.prepare(libc, child)\n";

/**
 * A copy of the reaper that pauses for half a second between its fork and its prepare, so that this
 * test can stop it there, after its arm, until its child's report window has closed.
 */
function stalledReaper(path: string): string {
  const source = readFileSync(path, "utf8");
  if (source.split(BEFORE_PREPARE).length !== 2) {
    throw new Error(`${path}: the prepare step is not where this test pauses the reaper`);
  }
  const copy = join(root, `omp-reaper-stalled-${randomUUID()}`);
  writeFileSync(
    copy,
    source.replace(
      BEFORE_PREPARE,
      "    if report is not None:\n        time.sleep(0.5)\n        report.prepare(libc, child)\n"
    ),
    { mode: 0o755 }
  );
  return copy;
}

interface Start {
  /** The marker for the held subject, chosen from this test's own read of it; "" for none. */
  readonly marker?: (held: ProcView) => string;
  readonly legacyParent?: number;
  /** Start the subject from a predecessor carrying its own marker that exits first. */
  readonly adopted?: boolean;
  /** Start the subject through the new reaper with launch data, instead of the test's stand-in. */
  readonly reaper?: ReaperMode;
}

interface ReaperRun {
  readonly reaperPid: number;
  readonly tracerPid: string | undefined;
  /** The filler packets queued on the reaper's end before it started. */
  readonly filled: number;
  /** What the launcher's end held once the subject held, or "closed" when that end was closed. */
  readonly packets: readonly Packet[] | "closed";
  /** What the launcher's end got after that, once the reaper had exited: nothing, on every path. */
  readonly late: readonly Packet[] | "closed";
  /** CLOCK_MONOTONIC when the subject held, after the reaper's child ran its command. */
  readonly heldAt: bigint;
  readonly dataFile: string;
}

interface Launch {
  /** The process this test started: the subject, its predecessor, the reaper or its tracer. */
  readonly startedPid: number;
  /** The subject before its exec, read by this test from /proc while the subject held. */
  readonly held: ProcView;
  readonly sentMarker: string;
  readonly predecessor?: {
    readonly view: ProcView;
    readonly marker: string;
    readonly exit: number;
  };
  readonly reaper?: ReaperRun;
  readonly before: Observation;
  readonly beforeView: ProcView;
  readonly beforeKernel: KernelView;
  readonly after: AfterObservation;
  readonly afterView: ProcView;
  readonly afterKernel: KernelView;
  /** The identity of the report socket end handed over as descriptor 3. */
  readonly socket: string;
  /** The started process's exit status, or null for a predecessor's adopted subject. */
  readonly exit: number | null;
  readonly stderr: string;
  readonly extra: readonly string[];
}

async function launch(start: Start): Promise<Launch> {
  const [kept, handed] = reportSocketPair();
  let keptOpen = true;
  const closeKept = (): void => {
    if (!keptOpen) return;
    keptOpen = false;
    libc().close(kept);
  };
  cleanup.push(closeKept);
  const socket = readlinkSync(`/proc/self/fd/${handed}`);
  const [holdRead, holdWrite] = holdPipe();
  let holding = true;
  const subjectEnv: Record<string, string> = {
    ...bunCacheOff,
    BUN_OPTIONS: `--preload=${bunOptionsPath(CAPTURE)} --preload=${bunOptionsPath(production)}`,
  };
  if (start.legacyParent !== undefined) subjectEnv[LEGACY_PARENT] = String(start.legacyParent);
  const envelope = { [ENDPOINT]: String(REPORT_FD), [DATA]: String(DATA_FD) };
  const heldExec = ["/bin/sh", "-c", HELD_EXEC, "subject", process.execPath, SUBJECT];

  let argv = heldExec;
  // A stand-in start hands the envelope's names and socket straight to the subject, as a chain
  // that left them would; the reaper takes them and restores the subject's environment from data.
  let env: Record<string, string> = { ...subjectEnv, ...envelope };
  let dataFd: number | undefined;
  let dataFile = "";
  let filled = 0;
  if (start.reaper !== undefined) {
    if (reaper === undefined || !isAbsolute(reaper)) {
      throw new Error(`LEGION_TEST_SUBREAPER is ${JSON.stringify(reaper)}, not an absolute path`);
    }
    dataFile = join(root, `launch-data-${randomUUID()}`);
    writeFileSync(dataFile, encodeLaunchData(subjectEnv));
    dataFile = realpathSync(dataFile);
    dataFd = openSync(dataFile, "r");
    env = envelope;
    if (start.reaper === "traced")
      argv = ["/usr/bin/python3", "-I", "-c", TRACER, reaper, ...heldExec];
    else if (start.reaper === "timeout") argv = [stalledReaper(reaper), ...heldExec];
    else argv = [reaper, ...heldExec];
    if (start.reaper === "full" || start.reaper === "full-after-arm") filled = fillQueue(handed);
    // Room for exactly one more packet: the arm. The prepare finds the queue full.
    if (start.reaper === "full-after-arm" && receive(kept, { limit: 1 }).length !== 1) {
      throw new Error("no filler to take back");
    }
    if (start.reaper === "closed") closeKept();
  } else if (start.adopted) {
    argv = ["/bin/sh", "-c", PREDECESSOR, "predecessor", process.execPath, SUBJECT, HELD_EXEC];
  }
  const child = Bun.spawn(argv, {
    cwd: root,
    env,
    stdio:
      dataFd === undefined
        ? [holdRead, "pipe", "pipe", handed]
        : [holdRead, "pipe", "pipe", handed, dataFd],
  });
  libc().close(handed);
  libc().close(holdRead);
  if (dataFd !== undefined) closeSync(dataFd);
  let subjectPid = child.pid;
  cleanup.push(async () => {
    if (holding) {
      libc().close(holdWrite);
      if (subjectPid !== child.pid) {
        try {
          process.kill(subjectPid, "SIGKILL");
        } catch (error) {
          if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error;
        }
      }
      child.kill("SIGKILL");
    }
    await child.exited;
  });
  const send = (line: string): void => {
    writeSync(holdWrite, `${line}\n`);
  };
  const nextLine = lineReader(child.stdout as ReadableStream<Uint8Array>);
  const stderr = new Response(child.stderr as ReadableStream<Uint8Array>).text();

  let predecessor: Launch["predecessor"];
  let timeoutArm: Packet[] = [];
  if (start.adopted) {
    const view = procStat(child.pid);
    const marker = `${view.pid}:${view.tick}`;
    send(marker);
    subjectPid = (await record<{ pid: number }>(nextLine, "held", stderr)).pid;
    predecessor = { view, marker, exit: await child.exited };
  } else {
    // The timeout row stops the reaper once its arm is sent, before its prepare, and continues it
    // once its child has given up at the end of the report window and run its command.
    const armed = start.reaper === "timeout" ? receive(kept, { limit: 1, wait: true }) : [];
    if (start.reaper === "timeout") {
      if (armed[0]?.kind !== ARM)
        throw new Error(`the reaper sent no arm: ${JSON.stringify(armed)}`);
      process.kill(child.pid, "SIGSTOP");
    }
    subjectPid = (await record<{ pid: number }>(nextLine, "held", stderr)).pid;
    if (start.reaper === "timeout") process.kill(child.pid, "SIGCONT");
    timeoutArm = armed;
  }
  const heldAt = monotonicNow();
  const held = procStat(subjectPid);
  let reaperRun: Omit<ReaperRun, "late"> | undefined;
  if (start.reaper !== undefined) {
    const packets = keptOpen ? [...timeoutArm, ...receive(kept)] : "closed";
    // The launcher's end refuses the delivered commit: it reads it and closes, granting nothing.
    if (start.reaper === "rejected-commit") closeKept();
    reaperRun = {
      reaperPid: held.parent,
      tracerPid: tracerOf(held.parent),
      filled,
      packets,
      heldAt,
      dataFile,
    };
  }
  const sentMarker = start.marker?.(held) ?? "";
  send(sentMarker);
  const before = await record<Observation>(nextLine, "before", stderr);
  const beforeView = procStat(subjectPid);
  const beforeKernel = kernelView(subjectPid);
  send("");
  const after = await record<AfterObservation>(nextLine, "after", stderr);
  const afterView = procStat(subjectPid);
  const afterKernel = kernelView(subjectPid);
  send("");
  holding = false;
  libc().close(holdWrite);
  const extra: string[] = [];
  for (let line = await nextLine(); line !== undefined; line = await nextLine()) extra.push(line);
  const exit = start.adopted ? null : await child.exited;
  return {
    startedPid: child.pid,
    held,
    sentMarker,
    predecessor,
    reaper: reaperRun && { ...reaperRun, late: keptOpen ? receive(kept) : "closed" },
    before,
    beforeView,
    beforeKernel,
    after,
    afterView,
    afterKernel,
    socket,
    exit,
    stderr: await stderr,
    extra,
  };
}

function launchValues(
  env: Readonly<Record<string, string | null>> | "denied"
): Partial<ObservedValues> | "denied" {
  if (env === "denied") return env;
  const out: Partial<ObservedValues> = {};
  for (const name of [MARKER, ENDPOINT, DATA, LEGACY_PARENT] as const)
    out[name] = env[name] ?? null;
  return out;
}

/** The report socket and launch data file among a process's descriptors: none, past the reaper. */
function launchDescriptors(
  run: Launch,
  descriptors: Readonly<Record<string, string>> | "denied"
): string[] | "denied" {
  if (descriptors === "denied") return descriptors;
  return Object.values(descriptors).filter(
    (identity) => identity === run.socket || identity === run.reaper?.dataFile
  );
}

/**
 * The checks every row shares: one live subject, held from before its exec until after the
 * production preload; the production preload loaded after the test preload with the bytes this test
 * reads; and the incoming marker, variables and report descriptor, read in the subject and by this
 * test before the production preload runs.
 */
function expectHeldSubject(
  run: Launch,
  arrives: { marker: string | null; legacyParent?: number; stderr?: string }
): void {
  expect({ exit: run.exit, stderr: run.stderr, extra: run.extra }).toEqual({
    exit: run.predecessor === undefined ? 0 : null,
    stderr: arrives.stderr ?? "",
    extra: [],
  });
  const same = { pid: run.held.pid, tick: run.held.tick };
  for (const seen of [run.before, run.beforeView, run.after, run.afterView]) {
    expect({ pid: seen.pid, tick: seen.tick }).toEqual(same);
  }
  expect(run.before.parent).toBe(run.held.parent);
  expect(run.after.parent).toBe(run.held.parent);
  const loaders: Loader[] = [CAPTURE, production].map((path) => ({
    path,
    digest: createHash("sha256").update(readFileSync(path)).digest("hex"),
  }));
  expect(run.before.loaders).toEqual(loaders);
  const standIn = run.reaper === undefined;
  const arrived = {
    [MARKER]: arrives.marker,
    [ENDPOINT]: standIn ? String(REPORT_FD) : null,
    [DATA]: standIn ? String(DATA_FD) : null,
    [LEGACY_PARENT]: arrives.legacyParent === undefined ? null : String(arrives.legacyParent),
  };
  expect({
    dumpable: run.before.dumpable,
    processEnv: launchValues(run.before.processEnv),
    cEnv: run.before.cEnv,
    kernelEnviron: launchValues(run.beforeKernel.environ),
  }).toEqual({
    dumpable: 1,
    processEnv: arrived,
    cEnv: run.before.processEnv,
    kernelEnviron: arrived,
  });
  if (standIn) {
    const kernel = run.beforeKernel.descriptors;
    expect({
      inSubject: run.before.descriptors[String(REPORT_FD)],
      byTest: kernel === "denied" ? kernel : kernel[String(REPORT_FD)],
    }).toEqual({ inSubject: run.socket, byTest: run.socket });
  } else {
    expect({
      inSubject: launchDescriptors(run, run.before.descriptors),
      byTest: launchDescriptors(run, run.beforeKernel.descriptors),
    }).toEqual({ inSubject: [], byTest: [] });
  }
}

/**
 * The production preload's result, observed separately: the environment the subject's own code
 * sees, and the live kernel dumpability, from prctl in the subject and from /proc by this test.
 */
function expectAfterPreload(run: Launch, want: 0 | 1): void {
  const cleaned: ObservedValues = {
    [MARKER]: null,
    [ENDPOINT]: null,
    [DATA]: null,
    [LEGACY_PARENT]: null,
    BUN_OPTIONS: `--preload=${CAPTURE}`,
  };
  expect({ processEnv: run.after.processEnv, cEnv: run.after.cEnv }).toEqual({
    processEnv: cleaned,
    cEnv: cleaned,
  });
  if (run.reaper === undefined) expect(run.after.descriptors[String(REPORT_FD)]).toBe(run.socket);
  else expect(launchDescriptors(run, run.after.descriptors)).toEqual([]);
  expect(run.after.dumpable).toBe(want);
  if (uid === 0) {
    console.log(
      `uid 0: /proc/${run.held.pid}/status ownership does not show dumpability, so it is not compared`
    );
    return;
  }
  expect({
    statusOwnedBySubjectUid: run.afterKernel.statusOwner === uid,
    environ: run.afterKernel.environ === "denied" ? "denied" : "readable",
  }).toEqual({
    statusOwnedBySubjectUid: want === 1,
    environ: want === 1 ? "readable" : "denied",
  });
}

test.skipIf(notLinux)("launch preload: matching", async () => {
  const sibling = liveSibling();
  const run = await launch({
    marker: (held) => `${held.pid}:${held.tick}`,
    legacyParent: sibling.pid,
  });
  expect(run.held).toMatchObject({ pid: run.startedPid, parent: process.pid });
  expect(run.held.parent).not.toBe(sibling.pid);
  expectHeldSubject(run, { marker: `${run.held.pid}:${run.held.tick}`, legacyParent: sibling.pid });
  expect(run.sentMarker).toBe(`${run.before.pid}:${run.before.tick}`);
  expectAfterPreload(run, 0);
});

test.skipIf(notLinux)("launch preload: no-marker", async () => {
  const run = await launch({});
  expect(run.held).toMatchObject({ pid: run.startedPid, parent: process.pid });
  expectHeldSubject(run, { marker: null });
  expectAfterPreload(run, 1);
});

test.skipIf(notLinux)("launch preload: cleanup", async () => {
  const sibling = liveSibling();
  const run = await launch({
    marker: (held) => `${held.pid}:${held.tick}`,
    legacyParent: sibling.pid,
  });
  expectHeldSubject(run, { marker: `${run.held.pid}:${run.held.tick}`, legacyParent: sibling.pid });
  expectAfterPreload(run, 0);
  const handed = `[unset][unset][unset][unset][--preload=${CAPTURE}]`;
  expect(run.after.children).toEqual({ bunSpawn: handed, nodeSpawn: handed });
});

test.skipIf(notLinux)("launch preload: adopted-stale", async () => {
  const run = await launch({ adopted: true });
  const predecessor = run.predecessor;
  if (predecessor === undefined) throw new Error("the row started no predecessor");
  console.log(
    `adopted survivor ${run.held.pid} (tick ${run.held.tick}) of predecessor ${predecessor.view.pid}, now under ${run.held.parent}, carrying ${predecessor.marker}`
  );
  expect(predecessor.exit).toBe(0);
  expect(run.held.pid).not.toBe(predecessor.view.pid);
  expect(run.held.parent).not.toBe(predecessor.view.pid);
  expect(run.before.parent).not.toBe(predecessor.view.pid);
  expect(predecessor.marker).toBe(`${predecessor.view.pid}:${predecessor.view.tick}`);
  expect(run.sentMarker).toBe("");
  expectHeldSubject(run, { marker: predecessor.marker });
  expectAfterPreload(run, 1);
});

test.skipIf(notLinux)("launch preload: legacy-direct", async () => {
  const run = await launch({ legacyParent: process.pid });
  expect(run.held).toMatchObject({ pid: run.startedPid, parent: process.pid });
  expectHeldSubject(run, { marker: null, legacyParent: process.pid });
  expectAfterPreload(run, 0);
});

test.skipIf(notLinux)("launch preload: legacy-other-parent", async () => {
  const sibling = liveSibling();
  const run = await launch({ legacyParent: sibling.pid });
  expect(run.held).toMatchObject({ pid: run.startedPid, parent: process.pid });
  expect(procStat(sibling.pid).tick).toBe(sibling.tick);
  expectHeldSubject(run, { marker: null, legacyParent: sibling.pid });
  expectAfterPreload(run, 1);
});

test.skipIf(notLinux)("launch preload: wrong-tick", async () => {
  const sibling = liveSibling();
  const run = await launch({
    marker: (held) => `${held.pid}:${BigInt(held.tick) + 1n}`,
    legacyParent: sibling.pid,
  });
  expect(run.sentMarker).toBe(`${run.held.pid}:${BigInt(run.held.tick) + 1n}`);
  expectHeldSubject(run, { marker: run.sentMarker, legacyParent: sibling.pid });
  expectAfterPreload(run, 1);
});

test.skipIf(notLinux)("launch preload: right-tick-wrong-pid", async () => {
  const sibling = liveSibling();
  const run = await launch({
    marker: (held) => `${sibling.pid}:${held.tick}`,
    legacyParent: sibling.pid,
  });
  // The other PID is live for the whole row and is not the subject's parent, and the tick is the
  // subject's own as read from /proc before its exec and by the subject before and after the preload.
  expect(procStat(sibling.pid)).toMatchObject({ pid: sibling.pid, tick: sibling.tick });
  expect(sibling.pid).not.toBe(run.held.pid);
  expect(run.held.parent).not.toBe(sibling.pid);
  expect(run.sentMarker).toBe(`${sibling.pid}:${run.held.tick}`);
  expect([run.before.tick, run.after.tick]).toEqual([run.held.tick, run.held.tick]);
  expectHeldSubject(run, { marker: run.sentMarker, legacyParent: sibling.pid });
  expectAfterPreload(run, 1);
});

function reaperRunOf(run: Launch): ReaperRun {
  if (run.reaper === undefined) throw new Error("the row did not start the reaper");
  const report = run.reaper;
  const described = (packets: readonly Packet[] | "closed"): string =>
    packets === "closed"
      ? "closed"
      : JSON.stringify(
          packets
            .filter((packet) => packet.magic !== FILLER)
            .map((packet) => [packet.kind, String(packet.value)])
        );
  console.log(
    `reaper ${report.reaperPid} (tracer ${report.tracerPid}), subject ${run.held.pid}, ${report.filled} fillers; report packets at the hold ${described(report.packets)}, after the exit ${described(report.late)}`
  );
  if (report.tracerPid === "0") expect(report.reaperPid).toBe(run.startedPid);
  expect(report.late === "closed" ? [] : shapes(report.late)).toEqual([]);
  return report;
}

function shapes(packets: readonly Packet[] | "closed"): Array<[string, number, number]> | "closed" {
  return packets === "closed"
    ? packets
    : packets.map((packet) => [packet.magic, packet.kind, packet.bytes]);
}

function reportOf(report: ReaperRun): readonly Packet[] {
  if (report.packets === "closed") throw new Error("the launcher's end was closed");
  return report.packets;
}

test.skipIf(noReaper)("launch preload: reaper-valid", async () => {
  const run = await launch({ reaper: "valid" });
  const report = reaperRunOf(run);
  expect(report.tracerPid).toBe("0");
  expect(shapes(report.packets)).toEqual([
    [PACKET_MAGIC, ARM, PACKET_BYTES],
    [PACKET_MAGIC, PREPARE, PACKET_BYTES],
    [PACKET_MAGIC, COMMIT, PACKET_BYTES],
  ]);
  const [, prepare, commit] = reportOf(report);
  expect({ prepared: prepare.value, committed: commit.value }).toEqual({
    prepared: BigInt(run.held.pid),
    committed: 0n,
  });
  expectHeldSubject(run, { marker: `${run.held.pid}:${run.held.tick}` });
  expectAfterPreload(run, 0);
});

test.skipIf(noReaper)("launch preload: rejected-commit", async () => {
  const run = await launch({ reaper: "rejected-commit" });
  const report = reaperRunOf(run);
  expect(shapes(report.packets)).toEqual([
    [PACKET_MAGIC, ARM, PACKET_BYTES],
    [PACKET_MAGIC, PREPARE, PACKET_BYTES],
    [PACKET_MAGIC, COMMIT, PACKET_BYTES],
  ]);
  expect(reportOf(report)[1].value).toBe(BigInt(run.held.pid));
  // The child carries its marker because its own send was delivered; the launcher's refusal of that
  // identity changes neither the marker nor what the preload does with it.
  expectHeldSubject(run, { marker: `${run.held.pid}:${run.held.tick}` });
  expectAfterPreload(run, 0);
});

test.skipIf(noReaper)("launch preload: reaper-timeout", async () => {
  const run = await launch({ reaper: "timeout" });
  const report = reaperRunOf(run);
  expect(shapes(report.packets)).toEqual([[PACKET_MAGIC, ARM, PACKET_BYTES]]);
  // The child ran its command only once the report window, from the arm, had closed: the reaper
  // was stopped before its prepare, and sent none once it was continued past the deadline.
  const [arm] = reportOf(report);
  expect(report.heldAt - arm.value >= REPORT_WINDOW_NS).toBe(true);
  // Continuing the reaper is a signal it may pass on to its command's group and name on stderr,
  // once it reaches its signal loop; that one line is all stderr may hold.
  const passedOn =
    /^omp-reaper: passing signal 18 \(SIGCONT\) on to process group (\d+): [^\n]*\n$/u.exec(
      run.stderr
    );
  if (passedOn !== null) expect(passedOn[1]).toBe(String(run.held.pid));
  expectHeldSubject(run, { marker: null, stderr: passedOn?.[0] ?? "" });
  expectAfterPreload(run, 1);
});

test.skipIf(noReaper)("launch preload: reaper-traced", async () => {
  const run = await launch({ reaper: "traced" });
  const report = reaperRunOf(run);
  expect(report.tracerPid).toBe(String(run.startedPid));
  expect(shapes(report.packets)).toEqual([]);
  expectHeldSubject(run, { marker: null });
  expectAfterPreload(run, 1);
});

test.skipIf(noReaper)("launch preload: reaper-closed", async () => {
  const run = await launch({ reaper: "closed" });
  const report = reaperRunOf(run);
  expect(report.packets).toBe("closed");
  expectHeldSubject(run, { marker: null });
  expectAfterPreload(run, 1);
});

test.skipIf(noReaper)("launch preload: reaper-full", async () => {
  const fillers = (count: number): Array<[string, number, number]> =>
    Array.from({ length: count }, (): [string, number, number] => [FILLER, 0, PACKET_BYTES]);
  // A queue that refuses the arm: no report at all.
  const refused = await launch({ reaper: "full" });
  const atArm = reaperRunOf(refused);
  expect(atArm.filled).toBeGreaterThan(0);
  expect(shapes(atArm.packets)).toEqual(fillers(atArm.filled));
  expectHeldSubject(refused, { marker: null });
  expectAfterPreload(refused, 1);
  // A queue with room for the arm alone: the prepare is refused, so the child gets no verdict.
  const late = await launch({ reaper: "full-after-arm" });
  const atPrepare = reaperRunOf(late);
  expect(shapes(atPrepare.packets)).toEqual([
    ...fillers(atPrepare.filled - 1),
    [PACKET_MAGIC, ARM, PACKET_BYTES],
  ]);
  expectHeldSubject(late, { marker: null });
  expectAfterPreload(late, 1);
});

test.skipIf(notLinux)(
  "a launch marker that is not the subject's own <pid>:<start tick> in plain decimal leaves it dumpable",
  async () => {
    for (const shape of [
      (held: ProcView) => `${held.pid}:bogus`,
      (held: ProcView) => `${held.pid}:0${held.tick}`,
      (held: ProcView) => `${held.pid}:${held.tick}:${held.tick}`,
      (held: ProcView) => `0${held.pid}:${held.tick}`,
      (held: ProcView) => `${held.pid}:`,
      (held: ProcView) => `:${held.tick}`,
    ]) {
      const run = await launch({ marker: shape });
      expectHeldSubject(run, { marker: run.sentMarker });
      expectAfterPreload(run, 1);
    }
  }
);
