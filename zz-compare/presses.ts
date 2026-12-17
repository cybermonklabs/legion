// The list keys' presses under two bounds, a press's time and its process's memory. A key that
// never returns loops on the thread that called it, where nothing can stop it, so a script makes
// its presses in a child process (`servePresses`) that announces each press before it starts it;
// the script's own process (`PressChild`) kills that child at a bound, takes the press in flight as
// passing it, and starts a new child from the next press.
import type { Subprocess } from "bun";
import { readFileSync, writeSync } from "node:fs";

/** The argument after which a script runs as its own press child. */
export const PRESS_CHILD = "--press-child";

/** The bound a press passed: `hang`, its time, or `memory`, its child's resident memory. */
export type Overrun = "hang" | "memory";

/** A press's outcome: what the child's press returned, or the bound it passed. */
export type Pressed<R> = { readonly result: R; readonly overrun?: undefined } | { readonly overrun: Overrun; readonly result?: undefined };

/** The time bound of one press, in seconds. */
export const PRESS_SECONDS = 2;
const TICK_MS = 50;

interface Job<P, R> {
  readonly text: string;
  readonly presses: readonly P[];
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
 *  another. A press whose announcement is `PRESS_SECONDS` old, or whose child's resident memory
 *  passes `mebibytes`, gets that bound as its outcome; its child is killed, and the job's later
 *  presses go to a new child. A child that throws out of a press or exits during one fails the job. */
export class PressChild<P, R> {
  readonly #command: readonly string[];
  readonly #mebibytes: number;
  #child: Child | undefined;
  #job: Job<P, R> | undefined;
  /** The job's index of the first press the child was sent. */
  #first = 0;
  #timer: Timer | undefined;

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
    const job: Job<P, R> = { done: 0, failure: undefined, presses, ready: [], text, waiting: [] };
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
    child.process.stdin.write(`${JSON.stringify({ presses: job.presses.slice(first), text: job.text })}\n`);
    child.process.stdin.flush();
    this.#timer ??= setInterval(() => this.#tick(), TICK_MS);
  }

  #spawn(): Child {
    const child: Child = { process: Bun.spawn({ cmd: [...this.#command], stderr: "inherit", stdin: "pipe", stdout: "pipe" }), started: undefined };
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
    const [tag, index] = line.split(" ", 2);
    if (job === undefined || this.#first + Number(index) !== job.done) throw new Error(`the press child's line ${JSON.stringify(line.slice(0, 80))} is out of turn`);
    if (tag === "S") {
      child.started = performance.now();
    } else if (tag === "R") {
      child.started = undefined;
      this.#deliver(job, { result: JSON.parse(line.slice(tag.length + index.length + 2)) });
    } else {
      this.#fail(job, new Error(`the press child threw at press ${job.done} on ${JSON.stringify(job.text)}: ${JSON.parse(line.slice(tag.length + index.length + 2))}`));
    }
  }

  #tick(): void {
    const child = this.#child;
    const job = this.#job;
    if (child === undefined || job === undefined || job.failure !== undefined || job.done === job.presses.length) {
      this.#stop();
      return;
    }
    if (child.started === undefined) return;
    const overrun: Overrun | undefined = residentMebibytes(child.process.pid) > this.#mebibytes
      ? "memory"
      : performance.now() - child.started > PRESS_SECONDS * 1000 ? "hang" : undefined;
    if (overrun === undefined) return;
    this.#child = undefined;
    child.process.kill("SIGKILL");
    const next = job.done + 1;
    this.#deliver(job, { overrun });
    if (next < job.presses.length) this.#send(job, next);
  }

  #exited(child: Child): void {
    if (this.#child !== child) return;
    this.#child = undefined;
    const job = this.#job;
    if (job === undefined || job.failure !== undefined || job.done === job.presses.length) return;
    const status = child.process.signalCode ?? `status ${child.process.exitCode}`;
    this.#fail(job, new Error(`the press child exited (${status}) during press ${job.done} on ${JSON.stringify(job.text)}`));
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

/** The child's side: reads jobs from its input, one JSON line each, and makes each job's presses
 *  in order with `press`, writing `S <i>` before press i starts and `R <i> <result JSON>` once it
 *  returns, or `E <i> <error JSON>` and exiting where it throws. Each line is written before the
 *  next step starts, so a press that never returns leaves its announcement with the parent. */
export async function servePresses<P, R>(press: (text: string, each: P) => R): Promise<void> {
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
      const job: { readonly text: string; readonly presses: readonly P[] } = JSON.parse(pending.slice(start, end));
      start = end + 1;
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
