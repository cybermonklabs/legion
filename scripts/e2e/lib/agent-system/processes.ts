import { closeSync, mkdirSync, openSync, readFileSync } from "node:fs";
import { createServer } from "node:net";
import { networkInterfaces } from "node:os";
import { join } from "node:path";

export type Start = {
  argv: string[];
  env?: Record<string, string>;
  cwd?: string;
  healthy?: () => Promise<unknown>;
  within?: number;
  onEnd?: (code: number | null) => void;
};
type Running = Start & { process: Bun.Subprocess };
export type Service = { stop: () => Promise<unknown>; start: () => Promise<unknown> };

export const tell = (...words: unknown[]) =>
  console.error(`${new Date().toISOString()} agent-system:`, ...words);

export async function until(what: string, seconds: number, met: () => Promise<unknown>) {
  const end = Date.now() + seconds * 1000;
  let why: unknown = "it gave no answer";
  while (Date.now() < end) {
    try {
      const got = await met();
      if (got) return got;
    } catch (error) {
      why = error;
    }
    await Bun.sleep(150);
  }
  throw new Error(`${what} did not come within ${seconds} s: ${why}`);
}

export const answers = (url: string, init?: RequestInit) => async () => {
  const answer = await fetch(url, { ...init, signal: AbortSignal.timeout(3000) });
  if (!answer.ok) throw new Error(`${url} answered ${answer.status}`);
  return true;
};

/** The address of this machine that is no loopback address. */
export function ownAddress(): string {
  const [own] = Object.values(networkInterfaces())
    .flatMap((each) => each ?? [])
    .filter(({ family, internal }) => family === "IPv4" && !internal);
  if (!own) throw new Error("this machine has no address of its own");
  return own.address;
}

const taken = new Set([13370, 13371]);

/** A port below those that the system gives to outgoing connections, which could take it before its
 * program listens. gVisor's begin at 16000. */
export async function freePort(host = "127.0.0.1"): Promise<number> {
  const opens = (port: number) =>
    new Promise<boolean>((resolve) => {
      const server = createServer();
      server.on("error", () => resolve(false));
      server.listen(port, host, () => server.close(() => resolve(true)));
    });
  for (let tries = 0; tries < 200; tries++) {
    const port = 10_000 + Math.floor(Math.random() * 6000);
    if (taken.has(port)) continue;
    taken.add(port);
    if (await opens(port)) return port;
  }
  throw new Error("no port is free");
}

export class Processes {
  private readonly running = new Map<string, Running>();
  private readonly known = new Map<string, Start>();
  private ending = false;
  constructor(readonly logs: string) {
    mkdirSync(logs, { recursive: true });
  }

  logOf = (name: string) => join(this.logs, `${name}.log`);

  async start(name: string, start: Start) {
    const output = openSync(this.logOf(name), "a");
    const child = Bun.spawn(start.argv, {
      cwd: start.cwd,
      env: start.env ?? { PATH: process.env.PATH ?? "" },
      stdio: ["ignore", output, output],
    });
    closeSync(output);
    const mine = { ...start, process: child };
    this.running.set(name, mine);
    this.known.set(name, start);
    let ended = false;
    child.exited.then((code) => {
      ended = true;
      if (this.ending || this.running.get(name) !== mine) return;
      this.running.delete(name);
      tell(`${name} ended by itself with ${code ?? child.signalCode}; see ${this.logOf(name)}`);
      start.onEnd?.(code);
    });
    const { healthy } = start;
    if (!healthy) return;
    const log = this.logOf(name);
    await until(`${name} (log ${log})`, start.within ?? 60, async () => ended || healthy());
    if (!ended) return;
    throw new Error(`${name} ended at its start:\n${readFileSync(log, "utf8").slice(-2000)}`);
  }

  async stop(name: string, signal: NodeJS.Signals = "SIGTERM") {
    const own = this.running.get(name);
    if (!own) return;
    this.running.delete(name);
    own.process.kill(signal);
    const late = setTimeout(() => own.process.kill("SIGKILL"), 10_000);
    await own.process.exited;
    clearTimeout(late);
  }

  async restart(name: string) {
    const own = this.running.get(name);
    if (!own) throw new Error(`${name} does not run`);
    await this.stop(name);
    await this.start(name, own);
  }

  /**
   * Takes POST /NAME/stop and POST /NAME/start at the URL that it gives, for a case without some of the services.
   * A start of a service that runs changes nothing, and a start ends when the service is healthy.
   */
  takeOrders(others: Record<string, Service>) {
    const own = (name: string): Service | undefined => {
      const start = this.known.get(name);
      if (!start) return others[name];
      const isRunning = () => this.running.has(name);
      return {
        stop: () => this.stop(name),
        start: async () => (isRunning() ? undefined : await this.start(name, start)),
      };
    };
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      idleTimeout: 0,
      fetch: async (request) => {
        const [, name, order] = new URL(request.url).pathname.split("/");
        const service = own(name);
        if (request.method !== "POST" || !service || (order !== "stop" && order !== "start"))
          return new Response("no such order\n", { status: 404 });
        try {
          await service[order]();
          tell(`${name}: ${order} by an order`);
          return new Response("done\n");
        } catch (error) {
          return new Response(`${error}\n`, { status: 500 });
        }
      },
    });
    return { url: server.url.origin, names: [...this.known.keys(), ...Object.keys(others)] };
  }

  async end() {
    this.ending = true;
    for (const name of [...this.running.keys()].reverse()) await this.stop(name);
  }
}

export async function run(argv: string[], options: { env?: Record<string, string> } = {}) {
  const child = Bun.spawn(argv, { env: options.env ?? process.env, stderr: "pipe", stdin: null });
  const [out, err] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  if ((await child.exited) !== 0) throw new Error(`${argv[0]} failed: ${err.trim() || out.trim()}`);
  return out;
}
