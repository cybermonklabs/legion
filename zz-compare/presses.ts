// The list keys' presses under two bounds, a press's time and its process's memory. A key that
// never returns loops on the thread that called it, where nothing can stop it, so a script makes
// its presses in a child process (`servePresses`) that announces each press before it starts it;
// the script's own process (`PressChild`) kills that child at a bound, takes the press in flight as
// passing it, and starts a new child from the next press.
//
// A press makes a fixed number of whole-text GFM reads, whose cost is the reader's: one read of a
// paragraph of deeply nested marks takes seconds by itself. So the child reads each text once
// before its presses, and the bounds of those presses scale with that read's time and memory.
import type { Subprocess } from "bun";
import { readFileSync, writeSync } from "node:fs";

/** The argument after which a script runs as its own press child. */
export const PRESS_CHILD = "--press-child";

/** The bound a press passed: `hang`, its time, or `memory`, its child's resident memory. */
export type Overrun = "hang" | "memory";

/** A time in ms and a resident memory in MiB. */
export interface TimeAndMemory {
  readonly ms: number;
  readonly mebibytes: number;
}

/** The read of a text the child made before its presses, its time and the child's peak resident
 *  memory during it, and the bounds of those presses that it set. */
interface Measured {
  readonly read: TimeAndMemory;
  readonly bound: TimeAndMemory;
}

/** A press that passed a bound: which one, with the read and bounds of its text. */
export interface Overran extends Measured {
  readonly overrun: Overrun;
  readonly result?: undefined;
}

/** A press's outcome: what the child's press returned, or the bound it passed. */
export type Pressed<R> = { readonly result: R; readonly overrun?: undefined } | Overran;

/** The time bound of a press's own work, outside its whole-text reads, in seconds. */
export const PRESS_SECONDS = 2;
/** The whole-text reads a press may make (`wholeReads`): a press that makes more fails, and its
 *  time bound is `PRESS_SECONDS` plus this many times one read of its text. The newline key reads
 *  nine texts, the text, each form it tries (at most four) and the text after a word typed at
 *  each, and every text of the sets the box reads in at most eight: its tree and its readings with
 *  probes for chains of marker-only lines. */
export const READS_PER_PRESS = 72;
/** A press's child may hold this multiple of its peak during one read of the text, where that
 *  passes the script's fixed bound. A press child at rest holds about 0.3 GiB, and this multiple of
 *  it stays under collect's fixed 512 MiB and the census's 1024 MiB, so a text whose read adds
 *  little keeps the fixed bound. */
export const MEMORY_MULTIPLE = 1.5;
const TICK_MS = 50;
/** collect presses each case's key in a job on the case's text and its typing in a job on the
 *  text the key left, so the last two texts' reads serve a text's later jobs. */
const KEPT_READS = 2;

/** The bounds in words, for a summary line: `mebibytes` is the script's fixed memory bound. */
export function boundRule(mebibytes: number): string {
  return `a press's time past ${PRESS_SECONDS} s + ${READS_PER_PRESS} × one GFM read of its text, or its child's resident memory past the larger of ${mebibytes} MiB and ${MEMORY_MULTIPLE} × the child's peak during that read`;
}

/** A press's read and bounds in words, for a log line. */
export function boundsInWords({ bound, read }: Measured): string {
  return `one read ${read.ms} ms at ${read.mebibytes} MiB, bounds ${bound.ms} ms and ${bound.mebibytes} MiB`;
}

/** micromark's `preprocess`, in its build and its `dev` build: every GFM read of a text calls it
 *  once on that text, `fromMarkdown`'s and a read through micromark's own `parse` alike. */
const PREPROCESS = /[\\/]micromark[\\/](?:dev[\\/])?lib[\\/]preprocess\.js$/;
const PREPROCESS_DECLARATION = "export function preprocess()";
/** The global through which each micromark loaded after `countWholeReads` hands over its texts. */
const READ_HOOK = "zz-compare whole-text read";
/** The micromark modules loaded through the hook. */
let hooked = 0;
/** The count of the press in flight (`wholeReads`): a read counts where its text is longer than
 *  `over`, and its stack goes to `stacks` where they are kept. */
let counting: { readonly over: number; reads: number; readonly stacks: string[] | undefined } | undefined;

/** Makes this process count whole-text reads (`wholeReads`): each micromark loaded after this
 *  call hands every text it reads to the count. A press child calls it before it loads the
 *  checkout. */
export function countWholeReads(): void {
  (globalThis as Record<symbol, unknown>)[Symbol.for(READ_HOOK)] = (value: unknown) => {
    if (counting === undefined || String(value).length <= counting.over) return;
    counting.reads++;
    counting.stacks?.push(new Error().stack ?? "");
  };
  Bun.plugin({
    name: READ_HOOK,
    setup(build) {
      build.onLoad({ filter: PREPROCESS }, ({ path }) => {
        const source = readFileSync(path, "utf8");
        const at = source.indexOf(PREPROCESS_DECLARATION);
        if (at === -1 || source.indexOf(PREPROCESS_DECLARATION, at + 1) !== -1) {
          throw new Error(`${path}: \`${PREPROCESS_DECLARATION}\` occurs other than once`);
        }
        hooked++;
        const contents = `${source.slice(0, at)}function uncounted()${source.slice(at + PREPROCESS_DECLARATION.length)}
export function preprocess() {
  const each = uncounted();
  const read = globalThis[Symbol.for(${JSON.stringify(READ_HOOK)})];
  return (value, encoding, end) => {
    read(value);
    return each(value, encoding, end);
  };
}
`;
        return { contents, loader: "js" };
      });
    },
  });
}

/** Runs `run`, one press, and hands `counted` its whole-text GFM reads, as the application's own
 *  count rows count them (`textarea-list-source-reading.test.ts`): each read of a text longer
 *  than half of `text`, the pressed text; a line read alone is none. */
export function wholeReads<T>(text: string, run: () => T, counted: (reads: number) => void): T {
  return countReads(text, run, undefined, counted);
}

/** The stack of each whole-text GFM read `run` makes (`wholeReads`), innermost frame first. */
export function wholeReadStacks(text: string, run: () => unknown): string[] {
  const stacks: string[] = [];
  const limit = Error.stackTraceLimit;
  Error.stackTraceLimit = 100;
  try {
    countReads(text, run, stacks, () => {});
  } finally {
    Error.stackTraceLimit = limit;
  }
  return stacks;
}

function countReads<T>(text: string, run: () => T, stacks: string[] | undefined, counted: (reads: number) => void): T {
  if (hooked === 0) throw new Error("no micromark was loaded through the whole-text read count (countWholeReads)");
  if (counting !== undefined) throw new Error("a whole-text read count started inside another");
  const count = { over: text.length / 2, reads: 0, stacks };
  counting = count;
  try {
    return run();
  } finally {
    counting = undefined;
    counted(count.reads);
  }
}

/** The most whole-text reads one press made, and how many presses made each number, fewest
 *  first. */
export function readTally(reads: Iterable<number>): { readonly max: number; readonly distribution: Readonly<Record<string, number>> } {
  const counts = new Map<number, number>();
  for (const each of reads) counts.set(each, (counts.get(each) ?? 0) + 1);
  return { distribution: Object.fromEntries([...counts].sort(([a], [b]) => a - b)), max: Math.max(0, ...counts.keys()) };
}

function tenths(value: number): number {
  return Math.round(value * 10) / 10;
}

interface Job<P, R> {
  readonly text: string;
  readonly presses: readonly P[];
  /** Undefined until the child has read `text`. */
  measured: Measured | undefined;
  /** Outcomes come in press order; `ready` holds those not yet taken, `waiting` the takers. */
  readonly ready: Pressed<R>[];
  readonly waiting: { readonly resolve: (pressed: Pressed<R>) => void; readonly reject: (error: Error) => void }[];
  done: number;
  failure: Error | undefined;
}

interface Child {
  readonly process: Subprocess<"pipe", "pipe", "inherit">;
  /** When the child announced its press in flight; undefined between presses. */
  started: number | undefined;
  /** The child's most resident memory seen while it reads a job's text; undefined outside it. */
  reading: number | undefined;
}

/** The child's resident memory in MiB; 0 once it is gone. */
function residentMebibytes(pid: number): number {
  let status: string;
  try {
    status = readFileSync(`/proc/${pid}/status`, "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT" || (error as NodeJS.ErrnoException).code === "ESRCH") return 0;
    throw error;
  }
  const match = /^VmRSS:\s+(\d+) kB$/m.exec(status);
  if (match === null) throw new Error(`/proc/${pid}/status holds no VmRSS line`);
  return Number(match[1]) / 1024;
}

/** The parent's side: one child at a time, running `command`, makes one job's presses after
 *  another, the child reading the job's text once before them where no read of it is kept. A press
 *  whose announcement is older than `PRESS_SECONDS` plus `READS_PER_PRESS` times that read's time,
 *  or whose child's resident memory passes the larger of `mebibytes` and `MEMORY_MULTIPLE` times the
 *  child's peak during that read, gets that bound as its outcome; its child is killed, and the
 *  job's later presses go to a new child. A child that throws out of a press or exits during one,
 *  or during its read, fails the job. */
export class PressChild<P, R> {
  readonly #command: readonly string[];
  readonly #mebibytes: number;
  #child: Child | undefined;
  #job: Job<P, R> | undefined;
  /** The job's index of the first press the child was sent. */
  #first = 0;
  #timer: Timer | undefined;
  /** The reads of the last `KEPT_READS` texts, by text, the last used last. */
  readonly #reads = new Map<string, Measured>();

  constructor(command: readonly string[], mebibytes: number) {
    this.#command = command;
    this.#mebibytes = mebibytes;
  }

  /** Makes `presses` on `text` in order; each call of the function it returns gives the next
   *  press's outcome. */
  presses(text: string, presses: readonly P[]): () => Promise<Pressed<R>> {
    const earlier = this.#job;
    if (earlier !== undefined && earlier.failure === undefined && earlier.done < earlier.presses.length) {
      throw new Error("a press job started before the one before it ended");
    }
    const measured = this.#reads.get(text);
    if (measured !== undefined) {
      this.#reads.delete(text);
      this.#reads.set(text, measured);
    }
    const job: Job<P, R> = { done: 0, failure: undefined, measured, presses, ready: [], text, waiting: [] };
    this.#job = job;
    if (presses.length > 0) this.#send(job, 0);
    return () => {
      const ready = job.ready.shift();
      if (ready !== undefined) return Promise.resolve(ready);
      if (job.failure !== undefined) return Promise.reject(job.failure);
      const { promise, reject, resolve } = Promise.withResolvers<Pressed<R>>();
      job.waiting.push({ reject, resolve });
      return promise;
    };
  }

  /** Every outcome of `presses` on `text`, in order. */
  all(text: string, presses: readonly P[]): Promise<Pressed<R>[]> {
    const next = this.presses(text, presses);
    return Promise.all(presses.map(() => next()));
  }

  async close(): Promise<void> {
    this.#stop();
    const child = this.#child;
    this.#child = undefined;
    if (child === undefined) return;
    child.process.kill();
    await child.process.exited;
  }

  #send(job: Job<P, R>, first: number): void {
    const child = this.#child ?? this.#spawn();
    this.#first = first;
    child.started = undefined;
    child.process.stdin.write(`${JSON.stringify({ presses: job.presses.slice(first), read: job.measured === undefined, text: job.text })}\n`);
    child.process.stdin.flush();
    this.#timer ??= setInterval(() => this.#tick(), TICK_MS);
  }

  #spawn(): Child {
    const child: Child = {
      process: Bun.spawn({ cmd: [...this.#command], stderr: "inherit", stdin: "pipe", stdout: "pipe" }),
      reading: undefined,
      started: undefined,
    };
    this.#child = child;
    const read = this.#read(child);
    void Promise.all([child.process.exited, read]).then(() => this.#exited(child));
    return child;
  }

  async #read(child: Child): Promise<void> {
    const decoder = new TextDecoder();
    let pending = "";
    for await (const chunk of child.process.stdout) {
      const searched = pending.length;
      pending += decoder.decode(chunk, { stream: true });
      let start = 0;
      for (let end = pending.indexOf("\n", searched); end >= 0; end = pending.indexOf("\n", start)) {
        if (this.#child === child) this.#line(child, pending.slice(start, end));
        start = end + 1;
      }
      pending = pending.slice(start);
    }
  }

  #line(child: Child, line: string): void {
    const job = this.#job;
    const [tag, field] = line.split(" ", 2);
    const outOfTurn = () => new Error(`the press child's line ${JSON.stringify(line.slice(0, 80))} is out of turn`);
    if (job === undefined) throw outOfTurn();
    if (job.measured === undefined) {
      if (tag === "B" && child.reading === undefined) {
        child.reading = Number(field);
      } else if (tag === "G" && child.reading !== undefined) {
        const [ms, after] = line.slice(2).split(" ").map(Number);
        const read = { mebibytes: tenths(Math.max(child.reading, after)), ms: tenths(ms) };
        child.reading = undefined;
        job.measured = {
          bound: { mebibytes: tenths(Math.max(this.#mebibytes, MEMORY_MULTIPLE * read.mebibytes)), ms: tenths(PRESS_SECONDS * 1000 + READS_PER_PRESS * read.ms) },
          read,
        };
        this.#reads.set(job.text, job.measured);
        const [oldest] = this.#reads.keys();
        if (this.#reads.size > KEPT_READS) this.#reads.delete(oldest);
      } else {
        throw outOfTurn();
      }
      return;
    }
    if (tag === "B" || tag === "G" || this.#first + Number(field) !== job.done) throw outOfTurn();
    if (tag === "S") {
      child.started = performance.now();
    } else if (tag === "R") {
      child.started = undefined;
      this.#deliver(job, { result: JSON.parse(line.slice(tag.length + field.length + 2)) });
    } else {
      this.#fail(job, new Error(`the press child threw at press ${job.done} on ${JSON.stringify(job.text)}: ${JSON.parse(line.slice(tag.length + field.length + 2))}`));
    }
  }

  #tick(): void {
    const child = this.#child;
    const job = this.#job;
    if (child === undefined || job === undefined || job.failure !== undefined || job.done === job.presses.length) {
      this.#stop();
      return;
    }
    if (child.reading !== undefined) {
      child.reading = Math.max(child.reading, residentMebibytes(child.process.pid));
      return;
    }
    const measured = job.measured;
    if (child.started === undefined || measured === undefined) return;
    const overrun: Overrun | undefined = residentMebibytes(child.process.pid) > measured.bound.mebibytes
      ? "memory"
      : performance.now() - child.started > measured.bound.ms ? "hang" : undefined;
    if (overrun === undefined) return;
    this.#child = undefined;
    child.process.kill("SIGKILL");
    const next = job.done + 1;
    this.#deliver(job, { ...measured, overrun });
    if (next < job.presses.length) this.#send(job, next);
  }

  #exited(child: Child): void {
    if (this.#child !== child) return;
    this.#child = undefined;
    const job = this.#job;
    if (job === undefined || job.failure !== undefined || job.done === job.presses.length) return;
    const status = child.process.signalCode ?? `status ${child.process.exitCode}`;
    this.#fail(job, new Error(`the press child exited (${status}) during ${child.reading === undefined ? `press ${job.done}` : "its read"} on ${JSON.stringify(job.text)}`));
  }

  #deliver(job: Job<P, R>, pressed: Pressed<R>): void {
    job.done++;
    const taker = job.waiting.shift();
    if (taker === undefined) job.ready.push(pressed);
    else taker.resolve(pressed);
    if (job.done === job.presses.length) this.#stop();
  }

  #fail(job: Job<P, R>, error: Error): void {
    job.failure = error;
    for (const taker of job.waiting.splice(0)) taker.reject(error);
    this.#stop();
    this.#child?.process.kill("SIGKILL");
    this.#child = undefined;
  }

  #stop(): void {
    clearInterval(this.#timer);
    this.#timer = undefined;
  }
}

/** The child's side: reads jobs from its input, one JSON line each. Where a job asks, it first
 *  reads the job's text once with `read`, writing `B <MiB>`, its resident memory, before and
 *  `G <ms> <MiB>`, the read's time and its resident memory then, after. Then it makes the job's
 *  presses in order with `press`, writing `S <i>` before press i starts and `R <i> <result JSON>`
 *  once it returns, or `E <i> <error JSON>` and exiting where it throws. Each line is written
 *  before the next step starts, so a press that never returns leaves its announcement with the
 *  parent. */
export async function servePresses<P, R>(press: (text: string, each: P) => R, read: (text: string) => unknown): Promise<void> {
  const send = (line: string) => {
    const bytes = Buffer.from(`${line}\n`);
    for (let at = 0; at < bytes.length; ) at += writeSync(1, bytes, at, bytes.length - at);
  };
  const decoder = new TextDecoder();
  let pending = "";
  for await (const chunk of Bun.stdin.stream()) {
    const searched = pending.length;
    pending += decoder.decode(chunk, { stream: true });
    let start = 0;
    for (let end = pending.indexOf("\n", searched); end >= 0; end = pending.indexOf("\n", start)) {
      const job: { readonly text: string; readonly presses: readonly P[]; readonly read: boolean } = JSON.parse(pending.slice(start, end));
      start = end + 1;
      if (job.read) {
        send(`B ${residentMebibytes(process.pid)}`);
        const started = performance.now();
        read(job.text);
        send(`G ${performance.now() - started} ${residentMebibytes(process.pid)}`);
      }
      for (const [index, each] of job.presses.entries()) {
        send(`S ${index}`);
        let result: R;
        try {
          result = press(job.text, each);
        } catch (error) {
          send(`E ${index} ${JSON.stringify(error instanceof Error ? (error.stack ?? error.message) : String(error))}`);
          process.exit(1);
        }
        send(`R ${index} ${JSON.stringify(result)}`);
      }
    }
    pending = pending.slice(start);
  }
}
