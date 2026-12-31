import assert from "node:assert/strict";
import { type ChildProcess, type ChildProcessWithoutNullStreams, spawn } from "node:child_process";
import { createHash } from "node:crypto";
import {
  appendFileSync,
  createReadStream,
  createWriteStream,
  mkdirSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  writeFileSync,
} from "node:fs";
import { createConnection, isIPv4, type Socket } from "node:net";
import { join } from "node:path";
import { Readable } from "node:stream";
import { pipeline } from "node:stream/promises";

export class Refusal extends Error {}

export function driverAddress(placement: "local" | "pod"): string {
  if (placement === "local") return "127.0.0.1";
  const address = process.env.HOST_RECORDS_ADVERTISE_HOST ?? "";
  if (!isIPv4(address) || address === "0.0.0.0")
    throw new Refusal(
      "A pod run needs HOST_RECORDS_ADVERTISE_HOST, the IPv4 address of this machine on the kind network"
    );
  return address;
}

export type Json = Record<string, any>;
export function jsonl(raw: string): Json[] {
  const end = raw.lastIndexOf("\n");
  return end < 0
    ? []
    : raw
        .slice(0, end)
        .split("\n")
        .filter((line) => line.trim() !== "")
        .map((line) => JSON.parse(line));
}
export function hostRecords(raw: string): Json[] {
  return [...new Map(jsonl(raw).map((row) => [row.id as string, row])).values()];
}
export async function* jsonlFile(path: string): AsyncGenerator<Json> {
  const decoder = new TextDecoder();
  let pending = "";
  for await (const bytes of createReadStream(path)) {
    pending += decoder.decode(bytes, { stream: true });
    for (let end = pending.indexOf("\n"); end >= 0; end = pending.indexOf("\n")) {
      const line = pending.slice(0, end);
      pending = pending.slice(end + 1);
      if (line.trim() !== "") yield JSON.parse(line) as Json;
    }
  }
}
export async function writeJsonlFile(
  path: string,
  rows: Iterable<unknown> | AsyncIterable<unknown>
): Promise<void> {
  async function* serialized(): AsyncGenerator<string> {
    for await (const row of rows) yield `${JSON.stringify(row)}\n`;
  }
  await pipeline(Readable.from(serialized()), createWriteStream(path, { mode: 0o600 }));
}
export function present(path: string): string {
  try {
    return readFileSync(path, "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return "";
    throw error;
  }
}
export function record(path: string, value: unknown): void {
  appendFileSync(path, `${JSON.stringify(value)}\n`, { mode: 0o600 });
}
export function text(value: unknown): string {
  if (typeof value === "string") return value;
  return Array.isArray(value)
    ? value.map((part) => (part?.type === "text" ? part.text : "")).join("\n")
    : "";
}
const QUOTED_NOTE =
  /while your last request was already running, so you have not read (?:it|them) yet\./;
/** Whether a text is the plugin's prompt that quotes notes which the agent has not read. */
export function quotesNotes(value: string): boolean {
  return QUOTED_NOTE.test(value);
}
const PLUGIN = "claude-envoy";
/** Whether a conversation row is a note that the plugin appended: a marked row, or from Claude Code 2.1.326 on an attachment of its own kind. */
export function isPluginNote(row: Json): boolean {
  return row.type === "attachment"
    ? row.attachment?.type === "plugin_note" && row.attachment.plugin === PLUGIN
    : row.isMeta === true && row.origin?.kind === "plugin" && row.origin.name === PLUGIN;
}
/** The id of the input that a conversation row holds: a prompt that entered a running turn keeps its own beside the row's. */
export function inputUuid(row: Json): string {
  return row.type === "attachment" && row.attachment?.type === "queued_command"
    ? row.attachment.source_uuid
    : row.uuid;
}
export function eligible(row: Json, session: string): boolean {
  if (
    row.sessionId !== session ||
    row.isSidechain === true ||
    row.agentId !== undefined ||
    row.isCompactSummary === true
  )
    return false;
  if (row.type === "attachment")
    return row.attachment?.type === "queued_command" || isPluginNote(row);
  if (row.type !== "user" || row.message?.role !== "user") return false;
  if (row.isMeta === true) {
    if (!isPluginNote(row)) return false;
  } else if (row.origin?.name === PLUGIN && quotesNotes(rowText(row))) return false;
  return !(
    Array.isArray(row.message.content) &&
    row.message.content.some((part: Json) => part.type === "tool_result")
  );
}
export function rowText(row: Json): string {
  if (row.type === "attachment" && isPluginNote(row)) return row.attachment.content.join("\n");
  return row.type === "attachment"
    ? [
        text(row.attachment?.prompt),
        ...(row.rendered ?? []).map((part: Json) => text(part.content)),
      ].join("\n")
    : text(row.message?.content);
}
/** The plugin's notes that Claude Code keeps back for the agent's next request, so that the conversation does not show them yet. */
export function heldNotes(raw: string): string[] {
  const notes = jsonl(raw).filter((row) => row.type === "attachment" && isPluginNote(row));
  const isSent = ({ attachment }: Json): boolean => attachment.content.length > 0;
  const sent = new Set(notes.filter(isSent).map(({ attachment }) => attachment.rowUuid));
  return notes
    .filter((row) => !isSent(row) && !sent.has(row.attachment.rowUuid))
    .map(({ attachment }) => (attachment.heldContent ?? []).join("\n"));
}
interface FinalHost {
  readonly active: boolean;
  readonly capture: (label: string) => Promise<void>;
}
/** Saves what each running host holds at the end. After a schedule that failed, a save that fails too is only printed, so that it hides nothing. */
export async function saveFinal(hosts: readonly FinalHost[], hasFailed: boolean): Promise<void> {
  for (const host of hosts) {
    if (!host.active) continue;
    try {
      await host.capture("final");
    } catch (error) {
      if (!hasFailed) throw error;
      console.error(`host-records final evidence was not saved: ${error}`);
    }
  }
}
/** Saves what a running host holds, as `saveFinal` does, and ends it. */
export async function endHost(
  host: FinalHost & { readonly kill: () => Promise<void> },
  hasFailed: boolean
): Promise<void> {
  if (!host.active) return;
  try {
    await saveFinal([host], hasFailed);
  } finally {
    await host.kill();
  }
}
/** Runs all of `works`, at most `atOnce` at a time, and fails with each failure among them. */
export async function sideBySide(
  works: readonly (() => Promise<void>)[],
  atOnce = works.length
): Promise<void> {
  const left = [...works];
  const failures: unknown[] = [];
  const lane = async (): Promise<void> => {
    for (let work = left.shift(); work !== undefined; work = left.shift())
      await work().catch((error: unknown) => failures.push(error));
  };
  await Promise.all(Array.from({ length: atOnce }, lane));
  if (failures.length === 1) throw failures[0];
  const refusals = failures.filter((failure): failure is Refusal => failure instanceof Refusal);
  if (refusals.length > 1 && refusals.length === failures.length)
    throw new Refusal(refusals.map(({ message }) => message).join(" ## "));
  if (failures.length > 1)
    throw new AggregateError(failures, failures.map((failure) => String(failure)).join(" ## "));
}
export function matching(raw: string, session: string, marker: string): Json[] {
  return jsonl(raw).filter((row) => eligible(row, session) && rowText(row).includes(marker));
}
/** Zeroes the marks that name a card's message, at the same length, so that only the record can hide a copy. */
export function withoutMarks(line: string): string {
  const hidden = line.replaceAll(
    /(?<=mark: )[0-9a-f]{24}(?: [0-9a-f]{24})*(?![0-9a-f ])/g,
    (marks) => marks.replaceAll(/[0-9a-f]/g, "0")
  );
  assert(
    !/mark: (?!0{24}(?: 0{24})*(?![0-9a-f ]))/.test(hidden),
    "A card's mark has a form that this driver does not hide"
  );
  return hidden;
}
/** The same line as if it had been written `ms` earlier, at the same length. */
export function aged(line: string, ms: number): string {
  return line
    .replaceAll(
      /(?<="(?:confirmedAt|seenAt|writtenAt|recordedAt|acceptedAt|queueAt)":)\d+/g,
      (at) => `${Number(at) - ms}`
    )
    .replaceAll(/(?<="timestamp":")[^"]+/g, (at) => new Date(Date.parse(at) - ms).toISOString());
}
const sha256 = (value: string): string => createHash("sha256").update(value).digest("hex");
/** A conversation as if each line that holds `words` were `ms` older, with the old and the new digest of those lines. */
export function agedRows(
  conversation: string,
  words: string,
  ms: number
): { conversation: string; digests: ReadonlyMap<string, string> } {
  const digests = new Map<string, string>();
  const lines = conversation.split("\n").map((line) => {
    if (!line.includes(words)) return line;
    const older = aged(line, ms);
    digests.set(sha256(`${line}\n`), sha256(`${older}\n`));
    return older;
  });
  return { conversation: lines.join("\n"), digests };
}
/** Records as if each one that names the message `id`, or one of its rows, were `ms` older. */
export function agedRecords(
  records: string,
  id: string,
  digests: ReadonlyMap<string, string>,
  ms: number
): string {
  return records
    .split("\n")
    .map((line) => {
      const named = [...digests].reduce((all, [old, now]) => all.replaceAll(old, now), line);
      return named !== line || line.includes(id) ? aged(named, ms) : line;
    })
    .join("\n");
}
const COMMAND_MS = 900_000;
function tail(value: string, limit: number): string {
  return value.length > limit ? `...${value.slice(-limit)}` : value;
}
function describe(observe: () => unknown): string {
  try {
    const seen = observe();
    return typeof seen === "string" ? seen : (JSON.stringify(seen) ?? "nothing");
  } catch (error) {
    return `unreadable: ${String(error)}`;
  }
}
export class DeadlineError extends Error {
  override readonly name = "DeadlineError";
  constructor(
    operation: string,
    readonly ms: number,
    readonly observed: string
  ) {
    super(`Timed out waiting for ${operation} (${ms} ms); last observed: ${observed}`);
  }
}
async function expire<T>(work: Promise<T>, ms: number, failure: () => DeadlineError): Promise<T> {
  const expired = Promise.withResolvers<never>();
  const timer = setTimeout(() => {
    const error = failure();
    console.error(`host-records wait expired: ${error.message}`);
    expired.reject(error);
  }, ms);
  try {
    return await Promise.race([work, expired.promise]);
  } finally {
    clearTimeout(timer);
  }
}
export function bounded<T>(
  operation: string,
  work: Promise<T>,
  ms: number,
  observe: () => unknown = () => "no answer"
): Promise<T> {
  return expire(work, ms, () => new DeadlineError(operation, ms, describe(observe)));
}
export async function until<T>(
  what: string,
  read: () => T | undefined | Promise<T | undefined>,
  ms = 60_000,
  observe?: () => unknown
): Promise<T> {
  const end = Date.now() + ms;
  let reads = 0;
  const failure = (progress: string) =>
    new DeadlineError(
      what,
      ms,
      observe === undefined ? progress : `${progress}; ${describe(observe)}`
    );
  do {
    reads += 1;
    const started = Date.now();
    const value = await expire((async () => read())(), Math.max(1, end - started), () =>
      failure(`read ${reads} had not returned after ${Date.now() - started} ms`)
    );
    if (value !== undefined) return value;
    await Bun.sleep(50);
  } while (Date.now() < end);
  const error = failure(`${reads} reads found nothing`);
  console.error(`host-records wait expired: ${error.message}`);
  throw error;
}
export function lines(stream: NodeJS.ReadableStream, receive: (row: string) => void): void {
  let pending = "";
  stream.setEncoding("utf8");
  stream.on("data", (chunk: string) => {
    pending += chunk;
    for (let end = pending.indexOf("\n"); end >= 0; end = pending.indexOf("\n")) {
      const row = pending.slice(0, end);
      pending = pending.slice(end + 1);
      receive(row);
    }
  });
}
type Member = { pid: number; parent: number; group: number; started: string };
function runningMember(pid: number): Member | undefined {
  let raw: string;
  try {
    raw = readFileSync(`/proc/${pid}/stat`, "utf8");
  } catch (error) {
    if (["ENOENT", "ESRCH"].includes((error as NodeJS.ErrnoException).code ?? "")) return undefined;
    throw error;
  }
  const fields = raw.slice(raw.lastIndexOf(")") + 2).split(" ");
  return fields[0] === "Z" || fields[0] === "X"
    ? undefined
    : { pid, parent: Number(fields[1]), group: Number(fields[2]), started: fields[19]! };
}
function send(pid: number, signal: "SIGSTOP" | "SIGKILL"): void {
  try {
    process.kill(pid, signal);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error;
  }
}
function stopTree(root: number): Member[] {
  const found = new Map<number, Member>();
  for (let size = -1; size !== found.size; ) {
    size = found.size;
    for (const each of readdirSync("/proc")
      .filter((name) => /^\d+$/.test(name))
      .flatMap((name) => runningMember(Number(name)) ?? [])) {
      if (found.has(each.pid) || !(each.group === root || found.has(each.parent))) continue;
      found.set(each.pid, each);
      send(each.pid, "SIGSTOP");
    }
  }
  return [...found.values()];
}
async function killTree(root: number, evidence?: string): Promise<void> {
  const members = stopTree(root);
  if (evidence !== undefined)
    record(evidence, {
      at: Date.now(),
      signal: "SIGKILL",
      processGroup: root,
      members: members.map(({ pid, started }) => ({
        pid,
        started,
        exe: (() => {
          try {
            return readlinkSync(`/proc/${pid}/exe`);
          } catch {
            return "exited";
          }
        })(),
      })),
    });
  for (const { pid } of members) send(pid, "SIGKILL");
  const left = () => members.filter(({ pid, started }) => runningMember(pid)?.started === started);
  await until(
    `every process of tree ${root} to end`,
    () => (left().length === 0 ? true : undefined),
    20_000,
    left
  );
}
async function settleChild<T>(
  child: ChildProcess,
  ended: Promise<T>,
  observe: () => unknown
): Promise<T> {
  const operation = `process ${child.pid} to exit and its output to close`;
  try {
    return await bounded(operation, ended, 5_000, observe);
  } catch (error) {
    if (!(error instanceof DeadlineError)) throw error;
    for (const stream of [child.stdin, child.stdout, child.stderr]) stream?.destroy();
    child.unref();
    return await bounded(operation, ended, 5_000, observe);
  }
}
export async function command(
  argv: string[],
  cwd?: string,
  env: NodeJS.ProcessEnv = process.env,
  ms = COMMAND_MS,
  input = ""
): Promise<string> {
  const child = spawn(argv[0]!, argv.slice(1), {
    cwd,
    env,
    detached: true,
    stdio: ["pipe", "pipe", "pipe"],
  });
  child.stdin.on("error", () => {});
  child.stdin.end(input);
  const out: Buffer[] = [],
    err: Buffer[] = [];
  child.stdout.on("data", (bytes: Buffer) => {
    out.push(bytes);
  });
  child.stderr.on("data", (bytes: Buffer) => {
    err.push(bytes);
  });
  const ended = Promise.withResolvers<number | NodeJS.Signals | null>();
  child.once("error", ended.reject);
  child.once("close", (code, signal) => ended.resolve(code ?? signal));
  const operation = `command ${argv.join(" ").slice(0, 500)}`;
  const seen = () => ({
    pid: child.pid,
    exit: child.exitCode ?? child.signalCode ?? "still running",
    stdout: tail(Buffer.concat(out).toString("utf8"), 1_000),
    stderr: tail(Buffer.concat(err).toString("utf8"), 1_000),
  });
  let status: number | NodeJS.Signals | null;
  try {
    status = await bounded(operation, ended.promise, ms, seen);
  } catch (error) {
    if (!(error instanceof DeadlineError) || child.pid === undefined) throw error;
    const problems: string[] = [];
    await killTree(child.pid).catch((problem: unknown) => {
      problems.push(String(problem));
    });
    await settleChild(child, ended.promise, seen).catch((problem: unknown) => {
      problems.push(String(problem));
    });
    throw problems.length === 0
      ? error
      : new DeadlineError(operation, ms, `${error.observed}; cleanup: ${problems.join("; ")}`);
  }
  if (status !== 0)
    throw new Error(
      `${argv[0]} ${argv.slice(1).join(" ")} exited ${status}: ${Buffer.concat(err).toString("utf8")}`
    );
  return Buffer.concat(out).toString("utf8");
}
export async function commandToFile(
  argv: string[],
  destination: string,
  env: NodeJS.ProcessEnv = process.env,
  ms = COMMAND_MS
): Promise<void> {
  const child = spawn(argv[0]!, argv.slice(1), {
    env,
    detached: true,
    stdio: ["ignore", "pipe", "pipe"],
  });
  let stderr = "";
  child.stderr.on("data", (bytes: Buffer) => {
    stderr = tail(stderr + bytes.toString("utf8"), 1_000);
  });
  const ended = Promise.withResolvers<number | NodeJS.Signals | null>();
  child.once("error", ended.reject);
  child.once("close", (code, signal) => ended.resolve(code ?? signal));
  const copied = pipeline(child.stdout, createWriteStream(destination, { mode: 0o600 }));
  const seen = () => ({
    pid: child.pid,
    exit: child.exitCode ?? child.signalCode ?? "still running",
    destination,
    stderr,
  });
  try {
    const [status] = await bounded(
      `streaming command ${argv.join(" ").slice(0, 500)}`,
      Promise.all([ended.promise, copied]),
      ms,
      seen
    );
    if (status !== 0) throw new Error(`${argv[0]} exited ${status}: ${stderr}`);
  } catch (error) {
    const cleanup: unknown[] = [];
    if (child.pid !== undefined && child.exitCode === null && child.signalCode === null) {
      await killTree(child.pid).catch((problem: unknown) => {
        cleanup.push(problem);
      });
    }
    await settleChild(child, ended.promise, seen).catch((problem: unknown) => {
      cleanup.push(problem);
    });
    await copied.catch((problem: unknown) => {
      cleanup.push(problem);
    });
    if (cleanup.length > 0)
      throw new AggregateError([error, ...cleanup], "The streaming command and its cleanup failed");
    throw error;
  }
}
export class Process {
  readonly child: ChildProcessWithoutNullStreams;
  readonly exited: Promise<number | null>;
  readonly rows: Json[] = [];
  constructor(
    argv: string[],
    readonly dir: string,
    env: NodeJS.ProcessEnv,
    cwd?: string
  ) {
    mkdirSync(dir, { recursive: true });
    writeFileSync(join(dir, "argv.json"), JSON.stringify(argv));
    this.child = spawn(argv[0]!, argv.slice(1), {
      cwd,
      env,
      detached: true,
      stdio: ["pipe", "pipe", "pipe"],
    });
    const ended = Promise.withResolvers<number | null>();
    this.child.once("error", ended.reject);
    this.child.once("close", ended.resolve);
    this.exited = ended.promise;
    this.child.stdout.on("data", (bytes) => appendFileSync(join(dir, "stdout.log"), bytes));
    this.child.stderr.on("data", (bytes) => appendFileSync(join(dir, "stderr.log"), bytes));
    lines(this.child.stdout, (row) => {
      if (row.startsWith("{")) this.rows.push(JSON.parse(row));
    });
  }
  write(value: unknown): void {
    this.child.stdin.write(`${JSON.stringify(value)}\n`);
  }
  observed(): Json {
    return {
      pid: this.child.pid,
      exit: this.child.exitCode ?? this.child.signalCode ?? "still running",
      stdout: tail(present(join(this.dir, "stdout.log")), 1_000),
      stderr: tail(present(join(this.dir, "stderr.log")), 1_000),
    };
  }
  async settle(): Promise<void> {
    await settleChild(this.child, this.exited, () => this.observed());
  }
  async kill(): Promise<void> {
    const pid = this.child.pid;
    assert(pid !== undefined, `The process of ${this.dir} never started`);
    try {
      await killTree(pid, join(this.dir, "termination.jsonl"));
    } finally {
      await this.settle();
    }
  }
}
async function socketCall(path: string, request: Json): Promise<Json> {
  const socket = createConnection(path);
  const result = Promise.withResolvers<Json>();
  let last = "no line";
  socket.once("error", result.reject);
  lines(socket, (line) => {
    last = tail(line, 1_000);
    try {
      const row = JSON.parse(line);
      if (row.id === request.id || row.requestId === request.requestId) result.resolve(row);
    } catch (error) {
      result.reject(error);
    }
  });
  socket.once("connect", () => socket.write(`${JSON.stringify(request)}\n`));
  try {
    return await bounded(
      `socket request ${request.kind ?? request.operation} on ${path}`,
      result.promise,
      30_000,
      () => ({ connecting: socket.connecting, last })
    );
  } finally {
    socket.destroy();
  }
}
export function cleanEnvironment(extra: NodeJS.ProcessEnv): NodeJS.ProcessEnv {
  const inherited = Object.fromEntries(
    [
      "HOME",
      "GOPATH",
      "GOCACHE",
      "GOMODCACHE",
      "BUN_INSTALL_CACHE_DIR",
      "npm_config_cache",
    ].flatMap((name) => (process.env[name] === undefined ? [] : [[name, process.env[name]]]))
  );
  return { PATH: process.env.PATH, LANG: "C.UTF-8", ...inherited, ...extra };
}
export class Rpc {
  readonly replies = new Map<string, Json>();
  readonly pending = new Map<string, ReturnType<typeof Promise.withResolvers<Json>>>();
  private last: Json | undefined;
  constructor(
    readonly socket: Socket,
    readonly evidence: string
  ) {
    lines(socket, (line) => {
      const row = JSON.parse(line);
      this.last = { type: row.type, id: row.id };
      record(evidence, { at: Date.now(), direction: "in", ...row });
      if (row.id) {
        this.replies.set(row.id, row);
        this.pending.get(row.id)?.resolve(row);
      }
    });
    const fail = (error: Error) => {
      for (const pending of this.pending.values()) pending.reject(error);
    };
    socket.on("error", fail);
    socket.once("close", () => fail(new Error(`The launcher connection closed; see ${evidence}`)));
  }
  async call(row: Json): Promise<Json> {
    assert(
      !this.socket.destroyed,
      `The launcher connection closed before ${row.type} ${row.id}; see ${this.evidence}`
    );
    const result = Promise.withResolvers<Json>();
    this.pending.set(row.id, result);
    record(this.evidence, { at: Date.now(), direction: "out", ...row });
    this.socket.write(`${JSON.stringify(row)}\n`);
    try {
      return await bounded(`launcher RPC ${row.type} ${row.id}`, result.promise, 90_000, () => ({
        lastFrame: this.last ?? "none",
        evidence: this.evidence,
      }));
    } finally {
      this.pending.delete(row.id);
    }
  }
}
