import assert from "node:assert/strict";
import { spawn, type ChildProcessWithoutNullStreams } from "node:child_process";
import { appendFileSync, existsSync, mkdirSync, readFileSync, readdirSync, readlinkSync, writeFileSync } from "node:fs";
import { createConnection, type Socket } from "node:net";
import { join } from "node:path";

export type Json = Record<string, any>;
export function jsonl(raw: string): Json[] {
  const end = raw.lastIndexOf("\n");
  return end < 0 ? [] : raw.slice(0, end).split("\n").filter((line) => line.trim() !== "").map((line) => JSON.parse(line));
}
export function present(path: string): string {
  try { return readFileSync(path, "utf8"); }
  catch (error) { if ((error as NodeJS.ErrnoException).code === "ENOENT") return ""; throw error; }
}
export function record(path: string, value: unknown): void { appendFileSync(path, `${JSON.stringify(value)}\n`); }
export function text(value: unknown): string {
  if (typeof value === "string") return value;
  return Array.isArray(value) ? value.map((part) => part?.type === "text" ? part.text : "").join("\n") : "";
}
export function eligible(row: Json, session: string): boolean {
  if (row.sessionId !== session || row.isSidechain === true || row.agentId !== undefined || row.isCompactSummary === true) return false;
  if (row.type === "attachment") return row.attachment?.type === "queued_command";
  return row.type === "user" && row.message?.role === "user" && row.isMeta !== true && !(Array.isArray(row.message.content) && row.message.content.some((part: Json) => part.type === "tool_result"));
}
export function rowText(row: Json): string {
  return row.type === "attachment" ? [text(row.attachment?.prompt), ...(row.rendered ?? []).map((part: Json) => text(part.content))].join("\n") : text(row.message?.content);
}
export function matching(raw: string, session: string, marker: string): Json[] { return jsonl(raw).filter((row) => eligible(row, session) && rowText(row).includes(marker)); }
export async function until<T>(what: string, read: () => T | undefined | Promise<T | undefined>, ms = 60_000): Promise<T> {
  const end = Date.now() + ms;
  do { const value = await read(); if (value !== undefined) return value; await Bun.sleep(50); } while (Date.now() < end);
  throw new Error(`Timed out waiting for ${what} (${ms} ms)`);
}
export function lines(stream: NodeJS.ReadableStream, receive: (row: string) => void): void {
  let pending = "";
  stream.setEncoding("utf8");
  stream.on("data", (chunk: string) => { pending += chunk; for (let end = pending.indexOf("\n"); end >= 0; end = pending.indexOf("\n")) { const row = pending.slice(0, end); pending = pending.slice(end + 1); receive(row); } });
}
export async function command(argv: string[], cwd?: string, env: NodeJS.ProcessEnv = process.env): Promise<string> {
  const child = Bun.spawn(argv, { cwd, env, stdin: "ignore", stdout: "pipe", stderr: "pipe" });
  const [out, err, status] = await Promise.all([new Response(child.stdout).text(), new Response(child.stderr).text(), child.exited]);
  if (status !== 0) throw new Error(`${argv[0]} ${argv.slice(1).join(" ")} exited ${status}: ${err}`);
  return out;
}
export class Process {
  readonly child: ChildProcessWithoutNullStreams;
  readonly exited: Promise<number | null>;
  readonly rows: Json[] = [];
  constructor(argv: string[], readonly dir: string, env: NodeJS.ProcessEnv, cwd?: string) {
    mkdirSync(dir, { recursive: true });
    writeFileSync(join(dir, "argv.json"), JSON.stringify(argv));
    this.child = spawn(argv[0]!, argv.slice(1), { cwd, env, detached: true, stdio: ["pipe", "pipe", "pipe"] });
    const ended = Promise.withResolvers<number | null>();
    this.child.once("error", ended.reject);
    this.child.once("close", ended.resolve);
    this.exited = ended.promise;
    this.child.stdout.on("data", (bytes) => appendFileSync(join(dir, "stdout.log"), bytes));
    this.child.stderr.on("data", (bytes) => appendFileSync(join(dir, "stderr.log"), bytes));
    lines(this.child.stdout, (row) => { if (row.startsWith("{")) this.rows.push(JSON.parse(row)); });
  }
  write(value: unknown): void { this.child.stdin.write(`${JSON.stringify(value)}\n`); }
  async kill(): Promise<void> {
    const pid = this.child.pid;
    assert(pid !== undefined);
    const members = readdirSync("/proc").filter((name) => /^\d+$/.test(name)).flatMap((name) => {
      const raw = present(`/proc/${name}/stat`); if (!raw) return [];
      const fields = raw.slice(raw.lastIndexOf(")") + 2).split(" ");
      return Number(fields[2]) === pid ? [{ pid: Number(name), started: fields[19], exe: (() => { try { return readlinkSync(`/proc/${name}/exe`); } catch { return "exited"; } })() }] : [];
    });
    record(join(this.dir, "termination.jsonl"), { at: Date.now(), signal: "SIGKILL", processGroup: pid, members });
    try { process.kill(-pid, "SIGKILL"); } catch (error) { if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error; }
    await this.exited;
    await until("every captured executable to terminate", () => members.every((member) => {
      const raw = present(`/proc/${member.pid}/stat`); if (!raw) return true;
      const fields = raw.slice(raw.lastIndexOf(")") + 2).split(" ");
      return fields[19] !== member.started || fields[0] === "Z" || fields[0] === "X";
    }) ? true : undefined);
  }
}
export async function socketCall(path: string, request: Json): Promise<Json> {
  const socket = createConnection(path);
  const result = Promise.withResolvers<Json>();
  const timer = setTimeout(() => result.reject(new Error(`Socket request ${request.kind ?? request.operation} timed out`)), 30_000);
  socket.once("error", result.reject);
  lines(socket, (line) => { try { const row = JSON.parse(line); if (row.id === request.id || row.requestId === request.requestId) result.resolve(row); } catch (error) { result.reject(error); } });
  socket.once("connect", () => socket.write(`${JSON.stringify(request)}\n`));
  try { return await result.promise; } finally { clearTimeout(timer); socket.destroy(); }
}
export function cleanEnvironment(extra: NodeJS.ProcessEnv): NodeJS.ProcessEnv {
  const inherited = Object.fromEntries(["HOME", "GOPATH", "GOCACHE", "GOMODCACHE", "BUN_INSTALL_CACHE_DIR", "npm_config_cache"].flatMap((name) => process.env[name] === undefined ? [] : [[name, process.env[name]]]));
  return { PATH: process.env.PATH, LANG: "C.UTF-8", ...inherited, ...extra };
}
export class Rpc {
  readonly replies = new Map<string, Json>();
  readonly pending = new Map<string, PromiseWithResolvers<Json>>();
  constructor(readonly socket: Socket, readonly evidence: string) {
    lines(socket, (line) => { const row = JSON.parse(line); record(evidence, { at: Date.now(), direction: "in", ...row }); if (row.id) { this.replies.set(row.id, row); this.pending.get(row.id)?.resolve(row); } });
    socket.on("error", (error) => { for (const pending of this.pending.values()) pending.reject(error); });
  }
  async call(row: Json): Promise<Json> {
    const result = Promise.withResolvers<Json>(); this.pending.set(row.id, result);
    record(this.evidence, { at: Date.now(), direction: "out", ...row });
    this.socket.write(`${JSON.stringify(row)}\n`);
    const timer = setTimeout(() => result.reject(new Error(`RPC ${row.id} timed out`)), 90_000);
    try { return await result.promise; } finally { this.pending.delete(row.id); clearTimeout(timer); }
  }
}
