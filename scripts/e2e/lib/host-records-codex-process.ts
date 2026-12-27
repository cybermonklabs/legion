import { readdirSync, readFileSync, readlinkSync } from "node:fs";
import { record, until } from "./host-records-runtime";

export type ProcessInfo = {
  pid: number;
  parent: number;
  started: string;
  state: string;
  argv: string[];
  exe: string;
};

function read<T>(operation: () => T): T | undefined {
  try {
    return operation();
  } catch (error) {
    if (
      ["ENOENT", "ESRCH", "EACCES", "EPERM"].includes((error as NodeJS.ErrnoException).code ?? "")
    )
      return undefined;
    throw error;
  }
}

/** A running process. One that has ended, or waits to be reaped, is undefined. */
export function inspect(pid: number): ProcessInfo | undefined {
  const raw = read(() => readFileSync(`/proc/${pid}/stat`, "utf8"));
  if (!raw) return undefined;
  const fields = raw.slice(raw.lastIndexOf(")") + 2).split(" ");
  if (fields[0] === "Z" || fields[0] === "X") return undefined;
  return {
    pid,
    state: fields[0]!,
    parent: Number(fields[1]),
    started: fields[19]!,
    argv: (read(() => readFileSync(`/proc/${pid}/cmdline`, "utf8")) ?? "").split("\0").slice(0, -1),
    exe: read(() => readlinkSync(`/proc/${pid}/exe`)) ?? "",
  };
}

/** The processes whose environment matches, with every descendant of theirs. */
export function owned(matches: (environment: readonly string[]) => boolean): ProcessInfo[] {
  const all = readdirSync("/proc")
    .filter((name) => /^\d+$/.test(name))
    .flatMap((name) => inspect(Number(name)) ?? []);
  const found = new Map(
    all
      .filter(({ pid }) => {
        const environment = read(() => readFileSync(`/proc/${pid}/environ`, "utf8"));
        return environment !== undefined && matches(environment.split("\0"));
      })
      .map((each) => [each.pid, each])
  );
  for (let size = -1; size !== found.size; ) {
    size = found.size;
    for (const each of all) if (found.has(each.parent)) found.set(each.pid, each);
  }
  return [...found.values()];
}

export function signal(pid: number, name: "SIGSTOP" | "SIGCONT" | "SIGKILL"): void {
  try {
    process.kill(pid, name);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error;
  }
}

export async function freeze(pid: number): Promise<void> {
  signal(pid, "SIGSTOP");
  await until(
    `process ${pid} to stop`,
    () => {
      const found = inspect(pid);
      if (!found) throw new Error(`Process ${pid} ended before it could be frozen`);
      return found.state === "T" ? true : undefined;
    },
    5_000
  );
}

/** Stops every matching process before it kills one, so none can act on the end of another. */
export async function killOwned(
  matches: (environment: readonly string[]) => boolean,
  evidence: string
): Promise<void> {
  const killed = new Map<string, ProcessInfo>();
  await until(
    "every process of the killed Codex host to end",
    () => {
      const found = owned(matches);
      for (const { pid } of found) signal(pid, "SIGSTOP");
      for (const { pid } of found) signal(pid, "SIGKILL");
      for (const each of found) killed.set(`${each.pid}:${each.started}`, each);
      return found.length === 0 ? true : undefined;
    },
    20_000
  );
  record(evidence, { at: Date.now(), signal: "SIGKILL", processes: [...killed.values()] });
}

export type QueueRun = {
  pid: number;
  started: string;
  at: number;
  message: string;
  frozen: boolean;
};

/** Observes each `codex queue` process that the plugin starts, apart from any record of the plugin's. */
export class QueueWatch {
  readonly runs: QueueRun[] = [];
  /** How many of the next runs to stop at their start, before Codex can store their message. */
  freezeNext = 0;
  private plugins: number[] = [];
  private scanAt = 0;
  private readonly seen = new Set<string>();
  private readonly timer: ReturnType<typeof setInterval>;
  constructor(
    readonly root: string,
    readonly evidence: string
  ) {
    this.timer = setInterval(() => this.look(), 4);
  }
  private look(): void {
    if (Date.now() >= this.scanAt) {
      this.plugins = owned((environment) => environment.includes(`CODEX_HOME=${this.root}/c`))
        .filter(({ argv }) => argv[1]?.endsWith("envoy-channel.js"))
        .map(({ pid }) => pid);
      this.scanAt = Date.now() + 250;
    }
    for (const plugin of this.plugins)
      for (const task of read(() => readdirSync(`/proc/${plugin}/task`)) ?? []) {
        for (const child of (
          read(() => readFileSync(`/proc/${plugin}/task/${task}/children`, "utf8")) ?? ""
        )
          .split(" ")
          .filter(Boolean)) {
          const found = inspect(Number(child));
          if (!found || this.seen.has(`${child}:${found.started}`)) continue;
          if (found.argv.length === 0 || found.argv[1]?.endsWith("envoy-channel.js")) continue;
          this.seen.add(`${child}:${found.started}`);
          if (found.argv[1] !== "queue") continue;
          const group = /^Tgid:\s*(\d+)$/m.exec(
            read(() => readFileSync(`/proc/${child}/status`, "utf8")) ?? ""
          )?.[1];
          if (group !== undefined && group !== child) continue;
          const frozen = this.freezeNext > 0;
          if (frozen) {
            this.freezeNext -= 1;
            signal(found.pid, "SIGSTOP");
          }
          const message =
            found.argv.find((word) => word.startsWith("--message="))?.slice("--message=".length) ??
            "";
          const run = { pid: found.pid, started: found.started, at: Date.now(), message, frozen };
          this.runs.push(run);
          record(this.evidence, run);
        }
      }
  }
  of(words: string, since = 0): QueueRun[] {
    return this.runs.slice(since).filter(({ message }) => message.includes(words));
  }
  async next(words: string, count = 1, since = 0): Promise<QueueRun> {
    return until(
      `codex queue run ${count} with ${words}`,
      () => this.of(words, since)[count - 1],
      60_000
    );
  }
  async ended(run: QueueRun, ms = 60_000): Promise<void> {
    await until(
      `codex queue process ${run.pid} to end`,
      () => (inspect(run.pid)?.started === run.started ? undefined : true),
      ms
    );
  }
  stop(): void {
    clearInterval(this.timer);
  }
}
