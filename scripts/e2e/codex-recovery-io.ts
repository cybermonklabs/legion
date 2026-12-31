import { dlopen, FFIType, ptr } from "bun:ffi";
import { type ChildProcess, spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import { closeSync, fsyncSync, openSync, readFileSync, writeFileSync } from "node:fs";
import { constants } from "node:os";
import { basename } from "node:path";
import { isDeepStrictEqual } from "node:util";

export class Unknown extends Error {}
export class Interrupted extends Unknown {}
export class Failure extends Error {}
export class StagingReadUnavailable extends Unknown {}
export class CleanupReopened extends Unknown {}
export class CleanupContradiction extends Unknown {}
export class IncompleteCreateObservation extends Unknown {}

export type RecordObject = Record<string, unknown>;
export type Environment = Record<string, string | undefined>;
export const equal = isDeepStrictEqual;
export const nonce = () => randomUUID().replaceAll("-", "");

let readMonotonicClock: ((value: BigInt64Array) => number) | undefined;

function monotonicClock(): (value: BigInt64Array) => number {
  const darwin = process.platform === "darwin";
  const clockId = darwin ? 6 : 1;
  const arch = process.arch === "arm64" ? "aarch64" : "x86_64";
  const libraries = darwin ? ["/usr/lib/libSystem.B.dylib"] : ["libc.so.6", `libc.musl-${arch}.so.1`, `/lib/ld-musl-${arch}.so.1`];
  for (const library of libraries) {
    try {
      const { symbols } = dlopen(library, { clock_gettime: { args: [FFIType.i32, FFIType.ptr], returns: FFIType.i32 } });
      return value => symbols.clock_gettime(clockId, ptr(value));
    } catch {
      continue;
    }
  }
  throw new Unknown("could not open the system monotonic clock for recovery deadlines");
}

export function now(): number {
  readMonotonicClock ??= monotonicClock();
  const value = new BigInt64Array(2);
  if (readMonotonicClock(value) !== 0 || value[0] < 0n || value[1] < 0n || value[1] >= 1_000_000_000n)
    throw new Unknown("could not read the system monotonic clock for recovery deadlines");
  return Number(value[0]) + Number(value[1]) / 1_000_000_000;
}

export function require(condition: unknown, message: string): asserts condition {
  if (!condition) throw new Unknown(message);
}

export function check(condition: unknown, message: string): asserts condition {
  if (!condition) throw new Failure(message);
}

class JsonFloat {
  readonly #source: string;

  constructor(readonly value: number, source: string) {
    this.#source = source;
  }

  source(): string {
    return this.#source;
  }
}

export function object(value: unknown): value is RecordObject {
  return value !== null && typeof value === "object" && !Array.isArray(value) && !(value instanceof JsonFloat);
}

export function record(value: unknown, message = "missing observation or malformed receipt"): RecordObject {
  require(object(value), message);
  return value;
}

export function list(value: unknown): value is unknown[] {
  return Array.isArray(value);
}

export function records(value: unknown, message = "missing observation or malformed receipt"): RecordObject[] {
  require(list(value) && value.every(object), message);
  return value;
}

export function named(value: unknown): value is string {
  return typeof value === "string" && value.trim().length > 0;
}

export function positive(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0;
}

export function nonnegative(value: unknown): value is number {
  return value === 0 || positive(value);
}

export function numberValue(value: unknown): number | undefined {
  return value instanceof JsonFloat ? value.value : typeof value === "number" ? value : undefined;
}

export function errno(error: unknown, code?: string): boolean {
  return object(error) && typeof error.code === "string" && (code === undefined || code === error.code);
}

export function message(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

const decode = new TextDecoder("utf-8", { fatal: true });
const parseWithSource: (text: string, revive: (key: string, value: unknown, context?: { source?: string }) => unknown) => unknown = JSON.parse;

export function parseJSON(raw: string | Buffer): unknown {
  return parseWithSource(typeof raw === "string" ? raw : decode.decode(raw), (_key, value, context) => {
    if (typeof value !== "number" || !Number.isInteger(value)) return value;
    const source = context?.source;
    require(source !== undefined, "could not read the native JSON number token");
    if (!/^-?\d+$/.test(source)) return new JsonFloat(value, source);
    return Number.isSafeInteger(value) ? value : BigInt(source);
  });
}

export function json(value: unknown, indent?: number): string {
  return JSON.stringify(value, (_key: string, item: unknown) => {
    const source = typeof item === "bigint" ? item.toString() : item instanceof JsonFloat ? item.source() : undefined;
    if (source === undefined) return item;
    if (!("rawJSON" in JSON) || typeof JSON.rawJSON !== "function") throw new Unknown("cannot retain native JSON number");
    const raw: unknown = JSON.rawJSON(source);
    return raw;
  }, indent);
}

export function readJSON(path: string): unknown {
  try {
    return parseJSON(readFileSync(path));
  } catch {
    throw new Unknown(`missing or invalid ${basename(path)} observation`);
  }
}

export function readObject(path: string): RecordObject {
  return record(readJSON(path), `missing or invalid ${basename(path)} observation`);
}

export function writeJSON(path: string, data: unknown, indent?: number, newline = false): void {
  writeFileSync(path, json(data, indent) + (newline ? "\n" : ""), { mode: 0o600 });
}

export function durableJSON(path: string, data: unknown, append = false): void {
  const fd = openSync(path, append ? "a" : "wx", 0o600);
  try {
    writeFileSync(fd, json(data) + (append ? "\n" : ""));
    fsyncSync(fd);
  } finally {
    closeSync(fd);
  }
}

export function adapterJSON(output: Buffer, operation: string): RecordObject {
  let data: unknown;
  try {
    data = parseJSON(output);
  } catch {
    throw new Unknown(`missing or invalid ${operation} observation`);
  }
  return record(data, `missing ${operation} object`);
}

export function shellQuote(arg: string): string {
  return `'${arg.replaceAll("'", "'\\''")}'`;
}

export const signals = ["SIGTERM", "SIGHUP", "SIGINT"] as const;
type Signal = (typeof signals)[number];

function interruption(signal: Signal): Interrupted {
  return new Interrupted(`interrupted by signal ${constants.signals[signal]}`);
}

export class Interrupts {
  private pending?: Signal;
  private deferred = false;
  private listener?: () => void;

  private receive(signal: Signal): void {
    this.pending ??= signal;
    if (!this.deferred) this.listener?.();
  }

  install(): () => void {
    const handlers = signals.map(signal => [signal, () => this.receive(signal)] as const);
    for (const [signal, handler] of handlers) process.on(signal, handler);
    return () => {
      for (const [signal, handler] of handlers) process.off(signal, handler);
    };
  }

  defer(value: boolean): void {
    this.deferred = value;
  }

  deliver(): void {
    if (!this.deferred && this.pending) {
      const signal = this.pending;
      this.pending = undefined;
      throw interruption(signal);
    }
  }

  async wait<T>(promise: Promise<T>): Promise<T> {
    const interrupted = Promise.withResolvers<never>();
    const notify = () => {
      try {
        this.deliver();
      } catch (error) {
        interrupted.reject(error);
      }
    };
    this.listener = notify;
    notify();
    try {
      return await Promise.race([promise, interrupted.promise]);
    } finally {
      if (this.listener === notify) this.listener = undefined;
    }
  }

  async pause(seconds: number): Promise<void> {
    const elapsed = Promise.withResolvers<void>();
    const timer = setTimeout(elapsed.resolve, seconds * 1000);
    try {
      await this.wait(elapsed.promise);
    } finally {
      clearTimeout(timer);
    }
  }
}

export const interrupts = new Interrupts();
export const pause = (seconds: number) => interrupts.pause(seconds);

export interface CommandOptions {
  env?: Environment;
  cwd?: string;
  deadline?: number;
  log?: string;
  nonzero?: typeof Unknown | typeof Failure;
  scoped?: boolean;
  stdin?: Buffer;
}

export type StartProcess = (argv: readonly string[], options: CommandOptions) => ChildProcess | Promise<ChildProcess>;
export const startProcess: StartProcess = (argv, options) => {
  const [command, ...args] = argv;
  return spawn(command, args, {
    cwd: options.cwd,
    env: options.env,
    detached: options.scoped,
    stdio: [options.stdin ? "pipe" : "ignore", "pipe", "pipe"],
  });
};

export interface CommandResult {
  code: number;
  stdout: Buffer;
  stderr: Buffer;
}

class CommandTimeout extends Error {}

async function bounded<T>(result: Promise<T>, seconds: number, signalState?: Interrupts | null): Promise<T> {
  const timeout = Promise.withResolvers<never>();
  const timer = setTimeout(() => timeout.reject(new CommandTimeout()), Math.max(0, seconds) * 1000);
  try {
    const pending = Promise.race([result, timeout.promise]);
    return await (signalState ? signalState.wait(pending) : pending);
  } finally {
    clearTimeout(timer);
  }
}

function kill(child: ChildProcess, group: boolean): void {
  if (!child.pid || (!group && (child.exitCode !== null || child.signalCode !== null))) return;
  try {
    process.kill(group ? -child.pid : child.pid, "SIGKILL");
  } catch (error) {
    if (!errno(error, "ESRCH")) throw error;
  }
}

export async function runCommand(
  argv: readonly string[], timeout: number, options: CommandOptions = {},
  start: StartProcess = startProcess, signalState: Interrupts | null = interrupts,
): Promise<CommandResult> {
  const stdout: Buffer[] = [];
  const stderr: Buffer[] = [];
  let child: ChildProcess | undefined;
  let exited: Promise<void> | undefined;
  let completed = false;
  const remaining = () => options.deadline === undefined ? timeout : Math.min(timeout, options.deadline - now());
  try {
    if (remaining() <= 0) throw new CommandTimeout();
    const started = start(argv, options);
    child = started instanceof Promise ? await started : started;
    const processChild = child;
    const leader = Promise.withResolvers<void>();
    exited = leader.promise;
    processChild.once("exit", () => leader.resolve());
    processChild.once("error", () => leader.resolve());
    if (processChild.exitCode !== null || processChild.signalCode !== null) leader.resolve();
    const close = Promise.withResolvers<number>();
    processChild.once("error", close.reject);
    processChild.once("close", (code, signal) => close.resolve(code ?? (signal ? -constants.signals[signal] : -1)));
    processChild.stdout?.on("data", (chunk: Buffer) => stdout.push(chunk));
    processChild.stderr?.on("data", (chunk: Buffer) => stderr.push(chunk));
    processChild.stdin?.on("error", () => {});
    if (options.stdin) processChild.stdin?.end(options.stdin);
    const code = await bounded(close.promise, remaining(), signalState);
    if (options.deadline !== undefined && now() >= options.deadline) throw new CommandTimeout();
    completed = true;
    return { code, stdout: Buffer.concat(stdout), stderr: Buffer.concat(stderr) };
  } catch (error) {
    if ((error instanceof CommandTimeout || error instanceof Interrupted) && options.log)
      writeFileSync(options.log, Buffer.concat([...stdout, ...stderr]), { mode: 0o600 });
    throw error;
  } finally {
    if (child && (options.scoped || !completed)) {
      try {
        kill(child, options.scoped === true);
      } finally {
        child.stdout?.destroy();
        child.stderr?.destroy();
        if (exited) await bounded(exited, 5);
      }
    }
    signalState?.deliver();
  }
}

export async function call(
  argv: readonly string[], operation: string, timeout: number, options: CommandOptions = {},
  start: StartProcess = startProcess,
): Promise<Buffer> {
  let result: CommandResult;
  try {
    result = await runCommand(argv, timeout, options, start);
  } catch (error) {
    if (error instanceof CommandTimeout || errno(error)) throw new Unknown(`${operation} unavailable or timed out`);
    throw error;
  }
  if (options.log) writeFileSync(options.log, Buffer.concat([result.stdout, result.stderr]), { mode: 0o600 });
  if (result.code) {
    const ErrorClass = result.code > 0 ? options.nonzero ?? Unknown : Unknown;
    throw new ErrorClass(`${operation} exited ${result.code}`);
  }
  return result.stdout;
}
