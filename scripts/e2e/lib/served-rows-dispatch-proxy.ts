import { appendFileSync, readdirSync, readFileSync, readlinkSync } from "node:fs";
import { createServer, type IncomingMessage, type Server, type ServerResponse } from "node:http";
import type { Socket } from "node:net";
import { type OwnedProcess, processStart } from "./session-recovery-host";

export type CallerRole = "bridge" | "claude" | "plugin" | "descendant" | "other" | "unknown";

export interface Caller {
  role: CallerRole;
  pid?: number;
  start?: string;
  argv?: string[];
}

export interface SessionProcesses {
  bridge?: OwnedProcess;
  claude?: OwnedProcess;
  plugin?: OwnedProcess;
  tree: number[];
}

export interface DispatchMatch {
  method?: string;
  path: RegExp;
  caller?: CallerRole;
}

export type DispatchAction =
  | { kind: "pass" }
  | { kind: "refuse"; status?: number; code?: string }
  | { kind: "drop" }
  | { kind: "hold"; at: "request" | "response" };

export type Release = "forward" | "drop";

export interface KillHold {
  drop(): void;
  end(): void;
}

export interface DispatchExchange {
  seq: number;
  at: number;
  method: string;
  path: string;
  caller: Caller;
  rule?: string;
  outcome: "forwarded" | "refused" | "dropped" | "failed";
  heldAt?: number;
  released?: Release;
  status?: number;
  code?: string;
  endedAt?: number;
  body?: string;
}

interface Held {
  exchange: DispatchExchange;
  release: (how: Release) => void;
}

export class DispatchRule {
  readonly matched: DispatchExchange[] = [];
  private readonly holding = new Set<Held>();
  private readonly waiting: ((exchange: DispatchExchange) => void)[] = [];
  private ended = false;

  constructor(
    readonly name: string,
    readonly match: DispatchMatch,
    readonly action: DispatchAction,
    private readonly retire: (rule: DispatchRule) => void
  ) {}

  reaches(method: string, path: string): boolean {
    if (this.ended) return false;
    if (this.match.method !== undefined && this.match.method !== method) return false;
    return this.match.path.test(path);
  }

  takes(method: string, path: string, caller: Caller): boolean {
    return (
      this.reaches(method, path) &&
      (this.match.caller === undefined || caller.role === this.match.caller)
    );
  }

  held(): DispatchExchange[] {
    return [...this.holding].map((held) => held.exchange);
  }

  whenHeld(): Promise<DispatchExchange> {
    const first = this.held()[0];
    if (first) return Promise.resolve(first);
    const { promise, resolve } = Promise.withResolvers<DispatchExchange>();
    this.waiting.push(resolve);
    return promise;
  }

  release(how: Release = "forward"): void {
    for (const held of [...this.holding]) {
      this.holding.delete(held);
      held.release(how);
    }
  }

  end(): void {
    this.ended = true;
    this.release("forward");
    this.retire(this);
  }

  hold(exchange: DispatchExchange): Promise<Release> {
    const { promise, resolve } = Promise.withResolvers<Release>();
    const held: Held = { exchange, release: resolve };
    this.holding.add(held);
    for (const waiter of this.waiting.splice(0)) waiter(exchange);
    return promise;
  }
}

const HOP_HEADERS: Record<string, true> = {
  host: true,
  connection: true,
  "keep-alive": true,
  "content-length": true,
  "transfer-encoding": true,
  upgrade: true,
};

const ANSWER_HEADERS_DROPPED: Record<string, true> = {
  "content-encoding": true,
  "content-length": true,
  "transfer-encoding": true,
  connection: true,
};

function argvOf(pid: number): string[] {
  try {
    return readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0").filter(Boolean).slice(0, 8);
  } catch {
    return [];
  }
}

function socketInode(from: number, to: number): string | undefined {
  for (const table of ["/proc/net/tcp", "/proc/net/tcp6"]) {
    let text: string;
    try {
      text = readFileSync(table, "utf8");
    } catch {
      continue;
    }
    for (const line of text.split("\n").slice(1)) {
      const fields = line.trim().split(/\s+/);
      const local = fields[1]?.split(":").at(-1);
      const remote = fields[2]?.split(":").at(-1);
      if (local === undefined || remote === undefined) continue;
      if (Number.parseInt(local, 16) === from && Number.parseInt(remote, 16) === to)
        return fields[9];
    }
  }
  return undefined;
}

function holds(pid: number, inode: string): boolean {
  const link = `socket:[${inode}]`;
  let fds: string[];
  try {
    fds = readdirSync(`/proc/${pid}/fd`);
  } catch {
    return false;
  }
  for (const fd of fds) {
    try {
      if (readlinkSync(`/proc/${pid}/fd/${fd}`) === link) return true;
    } catch {}
  }
  return false;
}

export class DispatchProxy {
  readonly exchanges: DispatchExchange[] = [];
  private readonly rules: DispatchRule[] = [];
  private readonly callers = new WeakMap<Socket, Caller>();
  private server: Server | undefined;
  private port = 0;
  private seq = 0;
  private rulesMade = 0;

  constructor(
    private readonly upstream: string,
    private readonly log: string,
    private readonly processes: () => SessionProcesses
  ) {}

  get url(): string {
    if (!this.server) throw new Error("the session's Dispatch proxy is not serving");
    return `http://127.0.0.1:${this.port}`;
  }

  async start(): Promise<void> {
    const server = createServer((request, response) => {
      void this.handle(request, response).catch((error: unknown) => {
        this.write({ kind: "proxy-error", error: String(error) });
        request.socket.destroy();
      });
    });
    const { promise, resolve, reject } = Promise.withResolvers<void>();
    server.once("error", reject);
    server.listen(0, "127.0.0.1", () => resolve());
    await promise;
    const address = server.address();
    if (address === null || typeof address === "string")
      throw new Error("the Dispatch proxy has no port");
    this.server = server;
    this.port = address.port;
  }

  stop(): void {
    for (const rule of [...this.rules]) rule.end();
    this.server?.closeAllConnections();
    this.server?.close();
  }

  rule(match: DispatchMatch, action: DispatchAction): DispatchRule {
    const name = `${action.kind}-${++this.rulesMade}`;
    const rule = new DispatchRule(name, match, action, (ended) => {
      const at = this.rules.indexOf(ended);
      if (at >= 0) this.rules.splice(at, 1);
    });
    this.rules.push(rule);
    this.write({
      kind: "rule",
      rule: name,
      method: match.method ?? null,
      path: match.path.source,
      caller: match.caller ?? null,
      action,
    });
    return rule;
  }

  holdForKill(match: DispatchMatch): KillHold {
    const hold = this.rule(match, { kind: "hold", at: "request" });
    const orphans = this.rule({ ...match, caller: "unknown" }, { kind: "drop" });
    return {
      drop: () => {
        hold.release("drop");
        hold.end();
      },
      end: () => {
        hold.end();
        orphans.end();
      },
    };
  }

  private write(event: object): void {
    appendFileSync(this.log, `${JSON.stringify({ at: Date.now(), ...event })}\n`);
  }

  private callerOf(socket: Socket): Caller {
    const known = this.callers.get(socket);
    if (known) return known;
    const port = socket.remotePort;
    const inode = port === undefined ? undefined : socketInode(port, this.port);
    let caller: Caller = { role: "unknown" };
    if (inode !== undefined) {
      const session = this.processes();
      const all = readdirSync("/proc")
        .filter((name) => /^\d+$/.test(name))
        .map(Number);
      const pid =
        session.tree.find((candidate) => holds(candidate, inode)) ??
        all.find((candidate) => !session.tree.includes(candidate) && holds(candidate, inode));
      if (pid !== undefined) {
        const start = processStart(pid);
        const role: CallerRole =
          pid === session.bridge?.pid
            ? "bridge"
            : pid === session.claude?.pid
              ? "claude"
              : pid === session.plugin?.pid
                ? "plugin"
                : session.tree.includes(pid)
                  ? "descendant"
                  : "other";
        caller = { role, pid, ...(start === undefined ? {} : { start }), argv: argvOf(pid) };
      }
    }
    if (caller.role !== "unknown") this.callers.set(socket, caller);
    return caller;
  }

  private async handle(request: IncomingMessage, response: ServerResponse): Promise<void> {
    const method = request.method ?? "GET";
    const url = request.url ?? "/";
    const path = url.split("?")[0] ?? url;
    const chunks: Buffer[] = [];
    for await (const chunk of request) chunks.push(chunk as Buffer);
    const body = Buffer.concat(chunks);
    const write = method !== "GET" && method !== "HEAD";
    const caller =
      write ||
      this.rules.some((rule) => rule.match.caller !== undefined && rule.reaches(method, path))
        ? this.callerOf(request.socket)
        : { role: "unknown" as const };
    const rule = this.rules.find((candidate) => candidate.takes(method, path, caller));
    const exchange: DispatchExchange = {
      seq: ++this.seq,
      at: Date.now(),
      method,
      path,
      caller,
      outcome: "forwarded",
      ...(rule ? { rule: rule.name } : {}),
      ...(write && body.length > 0 ? { body: body.toString("utf8").slice(0, 2048) } : {}),
    };
    rule?.matched.push(exchange);
    const finish = () => {
      exchange.endedAt = Date.now();
      if (write || rule) {
        this.exchanges.push(exchange);
        this.write({ kind: "exchange", ...exchange });
      }
    };
    const action = rule?.action ?? { kind: "pass" };
    if (action.kind === "refuse") {
      const status = action.status ?? 503;
      const code = action.code ?? "DATABASE_UNAVAILABLE";
      exchange.outcome = "refused";
      exchange.status = status;
      exchange.code = code;
      response.writeHead(status, { "content-type": "application/json" });
      response.end(
        JSON.stringify({ code, error: "the served rows' Dispatch proxy refuses this request" })
      );
      finish();
      return;
    }
    if (action.kind === "drop") {
      exchange.outcome = "dropped";
      request.socket.destroy();
      finish();
      return;
    }
    if (action.kind === "hold" && action.at === "request" && rule) {
      exchange.heldAt = Date.now();
      this.write({ kind: "held", seq: exchange.seq, at: "request", path, caller });
      const how = await rule.hold(exchange);
      exchange.released = how;
      if (how === "drop") {
        exchange.outcome = "dropped";
        request.socket.destroy();
        finish();
        return;
      }
    }
    const headers = new Headers();
    for (const [name, value] of Object.entries(request.headers)) {
      if (value === undefined || HOP_HEADERS[name]) continue;
      for (const each of Array.isArray(value) ? value : [value]) headers.append(name, each);
    }
    let answer: Response;
    try {
      answer = await fetch(new URL(url, this.upstream), {
        method,
        headers,
        redirect: "manual",
        ...(write && body.length > 0 ? { body } : {}),
      });
    } catch (error) {
      exchange.outcome = "failed";
      this.write({ kind: "upstream-error", seq: exchange.seq, error: String(error) });
      request.socket.destroy();
      finish();
      return;
    }
    exchange.status = answer.status;
    const out: Record<string, string> = {};
    answer.headers.forEach((value, name) => {
      if (!ANSWER_HEADERS_DROPPED[name]) out[name] = value;
    });
    if (action.kind === "hold" && action.at === "response" && rule) {
      const payload = Buffer.from(await answer.arrayBuffer());
      exchange.code = refusalCode(answer.status, payload);
      exchange.heldAt = Date.now();
      this.write({ kind: "held", seq: exchange.seq, at: "response", path, caller });
      const how = await rule.hold(exchange);
      exchange.released = how;
      if (how === "drop") {
        exchange.outcome = "dropped";
        request.socket.destroy();
        finish();
        return;
      }
      response.writeHead(answer.status, out);
      response.end(payload);
      finish();
      return;
    }
    if (!answer.ok) {
      const payload = Buffer.from(await answer.arrayBuffer());
      exchange.code = refusalCode(answer.status, payload);
      response.writeHead(answer.status, out);
      response.end(payload);
      finish();
      return;
    }
    response.writeHead(answer.status, out);
    finish();
    if (answer.body) {
      const reader = answer.body.getReader();
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        response.write(value);
      }
    }
    response.end();
  }
}

function refusalCode(status: number, payload: Buffer): string | undefined {
  if (status >= 200 && status < 300) return undefined;
  try {
    const code: unknown = JSON.parse(payload.toString("utf8")).code;
    return typeof code === "string" ? code : undefined;
  } catch {
    return undefined;
  }
}
