import { dlopen, FFIType, ptr, read as readPointer } from "bun:ffi";
import { AssertionError } from "node:assert";
import { AsyncLocalStorage } from "node:async_hooks";
import { createHash, randomUUID } from "node:crypto";
import {
  chmodSync,
  closeSync,
  constants,
  copyFileSync,
  existsSync,
  fsyncSync,
  lstatSync,
  mkdirSync,
  mkdtempSync,
  openSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  readSync,
  realpathSync,
  renameSync,
  rmSync,
  type Stats,
  statSync,
  utimesSync,
  writeFileSync,
  writeSync,
} from "node:fs";
import { connect, type Socket } from "node:net";
import { constants as osConstants } from "node:os";
import { dirname, join, relative } from "node:path";
import { isDeepStrictEqual } from "node:util";
import type { Server, Subprocess } from "bun";
import { PINS } from "./fetch-claude.ts";

// biome-ignore lint/suspicious/noExplicitAny: the rows read the bridge's journal records, Claude Code's transcript rows, inbox answers and model requests field by field; a typed record per kind would restate the schemas the rows exist to observe.
export type Rec = Record<string, any>;
export type Json = Rec[string];

export const SECOND_BLOCK = "CF_SECOND_BLOCK\n\u2603";
export const NON_TAKES: readonly string[] = ["refused", "undecided", "owed"];
export const EVIDENCE: readonly string[] = ["take", "output", "failed_write", "observed_row"];
export const TAKE_UNRECORDED = "take_unrecorded";
export const TRACED_CALLS =
  "openat,open,creat,write,writev,pwrite64,pwritev,pwritev2,read,readv,pread64,preadv,preadv2";
export const WRITE_CALLS: readonly string[] = [
  "write",
  "writev",
  "pwrite64",
  "pwritev",
  "pwritev2",
];
export const READ_CALLS: readonly string[] = ["read", "readv", "pread64", "preadv", "preadv2"];
export const SHM = "/dev/shm";
export const PAGE = 4096;

const O_CLOEXEC = 0o2000000;
const FIONREAD = 0x541b;
const SPLICE_F_NONBLOCK = 2;
const WNOHANG = 1;
const ECHILD = 10;

const libc = dlopen("libc.so.6", {
  tee: { args: [FFIType.i32, FFIType.i32, FFIType.u64, FFIType.u32], returns: FFIType.i64 },
  prctl: {
    args: [FFIType.i32, FFIType.u64, FFIType.u64, FFIType.u64, FFIType.u64],
    returns: FFIType.i32,
  },
  pipe2: { args: [FFIType.ptr, FFIType.i32], returns: FFIType.i32 },
  ioctl: { args: [FFIType.i32, FFIType.u64, FFIType.ptr], returns: FFIType.i32 },
  waitpid: { args: [FFIType.i32, FFIType.ptr, FFIType.i32], returns: FFIType.i32 },
  getpgrp: { args: [], returns: FFIType.i32 },
  clock_gettime: { args: [FFIType.i32, FFIType.ptr], returns: FFIType.i32 },
  strerror: { args: [FFIType.i32], returns: FFIType.cstring },
  __errno_location: { args: [], returns: FFIType.ptr },
}).symbols;

export class OSError extends Error {
  name = "OSError";
  constructor(
    readonly errno: number,
    strerror: string
  ) {
    super(`[Errno ${errno}] ${strerror}`);
  }
}

function lastOSError(): OSError {
  const at = libc.__errno_location();
  const number = at === null ? 0 : readPointer.i32(at, 0);
  return new OSError(number, String(libc.strerror(number)));
}

export function tee(fdIn: number, fdOut: number, length: number, flags: number): number {
  return Number(libc.tee(fdIn, fdOut, length, flags));
}

export function prctl(option: number, arg2 = 0, arg3 = 0, arg4 = 0, arg5 = 0): number {
  return libc.prctl(option, arg2, arg3, arg4, arg5);
}

export function pipe(): [number, number] {
  return pipe2(O_CLOEXEC);
}

function pipe2(flags: number): [number, number] {
  const fds = new Int32Array(2);
  if (libc.pipe2(ptr(fds), flags) !== 0) throw lastOSError();
  return [fds[0] ?? -1, fds[1] ?? -1];
}

export function getpgrp(): number {
  return libc.getpgrp();
}

function reapNoHang(pid: number): [number, number] | null {
  const status = new Int32Array(1);
  const found = libc.waitpid(pid, ptr(status), WNOHANG);
  if (found >= 0) return [found, status[0] ?? 0];
  const error = lastOSError();
  if (error.errno === ECHILD) return null;
  throw error;
}

const timespec = new BigInt64Array(2);

function clockNs(clock: number): bigint {
  libc.clock_gettime(clock, ptr(timespec));
  return (timespec[0] ?? 0n) * 1_000_000_000n + (timespec[1] ?? 0n);
}

export function monotonicNs(): bigint {
  return clockNs(1);
}

export function timeNs(): bigint {
  return clockNs(0);
}

export function monotonic(): number {
  return Number(monotonicNs()) / 1e9;
}

export function time(): number {
  return Number(timeNs()) / 1e9;
}

export class SetupError extends Error {
  name = "SetupError";
}

export class TimeoutError extends Error {
  name = "TimeoutError";
}

export class StopIteration extends Error {
  name = "StopIteration";
}

export class TimeoutExpired extends Error {
  name = "TimeoutExpired";
}

export function truthy(value: unknown): boolean {
  if (value === null || value === undefined || value === false || value === 0 || value === 0n) {
    return false;
  }
  if (typeof value === "string" || Array.isArray(value) || value instanceof Uint8Array) {
    return value.length > 0;
  }
  if (value instanceof Map || value instanceof Set) return value.size > 0;
  if (typeof value === "object") {
    const prototype = Object.getPrototypeOf(value);
    if (prototype === Object.prototype || prototype === null) return Object.keys(value).length > 0;
  }
  return true;
}

export function require(condition: unknown, reason: string): void {
  if (!truthy(condition)) throw new AssertionError({ message: reason });
}

export function setup(condition: unknown, reason: string): void {
  if (!truthy(condition)) throw new SetupError(reason);
}

export function get(record: Rec, key: string, fallback: Json = null): Json {
  return Object.hasOwn(record, key) ? record[key] : fallback;
}

export function next<T, F = never>(items: Iterable<T>, ...fallback: [F] | []): T | F {
  for (const item of items) return item;
  if (fallback.length > 0) return fallback[0] as F;
  throw new StopIteration("");
}

export function environ(key: string): string {
  const value = process.env[key];
  if (value === undefined) throw new Error(`KeyError: ${repr(key)}`);
  return value;
}

export function sha(data: Uint8Array): string {
  return createHash("sha256").update(data).digest("hex");
}

function pyFloat(value: number, json: boolean): string {
  if (Number.isNaN(value)) return json ? "NaN" : "nan";
  if (!Number.isFinite(value)) {
    if (json) return value > 0 ? "Infinity" : "-Infinity";
    return value > 0 ? "inf" : "-inf";
  }
  if (Number.isInteger(value)) {
    return Math.abs(value) < 1e21 ? String(value) : BigInt(value).toString();
  }
  const [mantissa = "", exponent = "0"] = Math.abs(value).toExponential().split("e");
  const digits = mantissa.replace(".", "");
  const point = Number(exponent) + 1;
  const sign = value < 0 ? "-" : "";
  if (point > -4 && point <= 16) {
    if (point <= 0) return `${sign}0.${"0".repeat(-point)}${digits}`;
    if (point >= digits.length) return `${sign}${digits}${"0".repeat(point - digits.length)}.0`;
    return `${sign}${digits.slice(0, point)}.${digits.slice(point)}`;
  }
  const shown = digits.length > 1 ? `${digits[0]}.${digits.slice(1)}` : digits;
  const power = point - 1;
  return `${sign}${shown}e${power < 0 ? "-" : "+"}${String(Math.abs(power)).padStart(2, "0")}`;
}

function quoteJson(text: string): string {
  return JSON.stringify(text).replace(
    /[\u007f-\uffff]/g,
    (unit) => `\\u${unit.charCodeAt(0).toString(16).padStart(4, "0")}`
  );
}

function plainEntries(value: object): [string, unknown][] {
  if (value instanceof Map) return [...value].map(([key, item]) => [String(key), item]);
  const prototype = Object.getPrototypeOf(value);
  if (prototype !== Object.prototype && prototype !== null) {
    throw new TypeError(`Object of type ${value.constructor.name} is not JSON serializable`);
  }
  return Object.entries(value);
}

function encode(value: unknown, indent: number | null, sortKeys: boolean, depth: number): string {
  if (value === null || value === undefined) return "null";
  if (typeof value === "boolean") return value ? "true" : "false";
  if (typeof value === "string") return quoteJson(value);
  if (typeof value === "number") return pyFloat(value, true);
  if (typeof value === "bigint") return value.toString();
  if (typeof value !== "object") {
    throw new TypeError(`Object of type ${typeof value} is not JSON serializable`);
  }
  const inner = indent === null ? "" : `\n${" ".repeat(indent * (depth + 1))}`;
  const outer = indent === null ? "" : `\n${" ".repeat(indent * depth)}`;
  const separator = indent === null ? ", " : ",";
  if (Array.isArray(value)) {
    if (value.length === 0) return "[]";
    const items = value.map((item) => encode(item, indent, sortKeys, depth + 1));
    return `[${inner}${items.join(separator + inner)}${outer}]`;
  }
  const entries = plainEntries(value);
  if (entries.length === 0) return "{}";
  if (sortKeys) entries.sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
  const items = entries.map(
    ([key, item]) => `${quoteJson(key)}: ${encode(item, indent, sortKeys, depth + 1)}`
  );
  return `{${inner}${items.join(separator + inner)}${outer}}`;
}

export function dumps(value: unknown, indent: number | null = null, sortKeys = false): string {
  return encode(value, indent, sortKeys, 0);
}

const utf8Strict = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });
const utf8Replace = new TextDecoder("utf-8", { ignoreBOM: true });

export function loads(raw: Uint8Array | string): Json {
  return JSON.parse(typeof raw === "string" ? raw : utf8Strict.decode(raw));
}

const unprintable = /^[\p{Cc}\p{Cf}\p{Cs}\p{Co}\p{Cn}\p{Zl}\p{Zp}\p{Zs}]$/u;

function reprEscape(point: number): string {
  if (point <= 0xff) return `\\x${point.toString(16).padStart(2, "0")}`;
  if (point <= 0xffff) return `\\u${point.toString(16).padStart(4, "0")}`;
  return `\\U${point.toString(16).padStart(8, "0")}`;
}

function reprString(text: string): string {
  const quote = text.includes("'") && !text.includes('"') ? '"' : "'";
  let out = quote;
  for (const char of text) {
    const point = char.codePointAt(0) ?? 0;
    if (char === quote || char === "\\") out += `\\${char}`;
    else if (char === "\t") out += "\\t";
    else if (char === "\n") out += "\\n";
    else if (char === "\r") out += "\\r";
    else if (point < 0x20 || point === 0x7f) out += reprEscape(point);
    else if (point < 0x7f || !unprintable.test(char)) out += char;
    else out += reprEscape(point);
  }
  return out + quote;
}

function reprBytes(data: Uint8Array): string {
  const text = Buffer.from(data).toString("latin1");
  const quote = text.includes("'") && !text.includes('"') ? '"' : "'";
  let out = `b${quote}`;
  for (const byte of data) {
    const char = String.fromCharCode(byte);
    if (char === quote || char === "\\") out += `\\${char}`;
    else if (char === "\t") out += "\\t";
    else if (char === "\n") out += "\\n";
    else if (char === "\r") out += "\\r";
    else if (byte < 0x20 || byte >= 0x7f) out += `\\x${byte.toString(16).padStart(2, "0")}`;
    else out += char;
  }
  return out + quote;
}

export function repr(value: unknown): string {
  if (value === null || value === undefined) return "None";
  if (typeof value === "boolean") return value ? "True" : "False";
  if (typeof value === "string") return reprString(value);
  if (typeof value === "number") return pyFloat(value, false);
  if (typeof value === "bigint") return value.toString();
  if (value instanceof Uint8Array) return reprBytes(value);
  if (Array.isArray(value)) return `[${value.map(repr).join(", ")}]`;
  if (value instanceof Set) {
    return value.size === 0 ? "set()" : `{${[...value].map(repr).join(", ")}}`;
  }
  if (value instanceof Map || typeof value === "object") {
    const entries = value instanceof Map ? [...value] : Object.entries(value);
    return `{${entries.map(([key, item]) => `${repr(key)}: ${repr(item)}`).join(", ")}}`;
  }
  return String(value);
}

export function reprPaths(paths: readonly string[]): string {
  return `[${paths.map((path) => `PosixPath(${reprString(path)})`).join(", ")}]`;
}

const STR_BREAKS = new Set([
  "\n",
  "\r",
  "\v",
  "\f",
  "\x1c",
  "\x1d",
  "\x1e",
  "\x85",
  "\u2028",
  "\u2029",
]);

export function splitlines(data: string, keepends?: boolean): string[];
export function splitlines(data: Uint8Array, keepends?: boolean): Buffer[];
export function splitlines(data: string | Uint8Array, keepends = false): (string | Buffer)[] {
  if (typeof data === "string") {
    const lines: string[] = [];
    let start = 0;
    for (let at = 0; at < data.length; at++) {
      const char = data[at] ?? "";
      if (!STR_BREAKS.has(char)) continue;
      const end = char === "\r" && data[at + 1] === "\n" ? at + 2 : at + 1;
      lines.push(data.slice(start, keepends ? end : at));
      start = end;
      at = end - 1;
    }
    if (start < data.length) lines.push(data.slice(start));
    return lines;
  }
  const bytes = Buffer.from(data.buffer, data.byteOffset, data.byteLength);
  const lines: Buffer[] = [];
  let start = 0;
  for (let at = 0; at < bytes.length; at++) {
    const byte = bytes[at];
    if (byte !== 0x0a && byte !== 0x0d) continue;
    const end = byte === 0x0d && bytes[at + 1] === 0x0a ? at + 2 : at + 1;
    lines.push(bytes.subarray(start, keepends ? end : at));
    start = end;
    at = end - 1;
  }
  if (start < bytes.length) lines.push(bytes.subarray(start));
  return lines;
}

export function readText(path: string, errors: "strict" | "replace" = "strict"): string {
  const decoder = errors === "strict" ? utf8Strict : utf8Replace;
  return decoder.decode(readFileSync(path)).replace(/\r\n?/g, "\n");
}

function statOrNull(path: string): Stats | null {
  try {
    return statSync(path);
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code;
    if (code === "ENOENT" || code === "ENOTDIR" || code === "EBADF" || code === "ELOOP")
      return null;
    throw error;
  }
}

export function isFile(path: string): boolean {
  return statOrNull(path)?.isFile() ?? false;
}

export function isDir(path: string): boolean {
  return statOrNull(path)?.isDirectory() ?? false;
}

function comparePaths(a: string, b: string): number {
  const left = a.split("/");
  const right = b.split("/");
  for (let at = 0; at < Math.min(left.length, right.length); at++) {
    const x = left[at] ?? "";
    const y = right[at] ?? "";
    if (x !== y) return x < y ? -1 : 1;
  }
  return left.length - right.length;
}

export function sortedPaths(paths: Iterable<string>): string[] {
  return [...paths].sort(comparePaths);
}

function fnmatch(pattern: string): RegExp {
  let source = "";
  for (let at = 0; at < pattern.length; at++) {
    const char = pattern[at] ?? "";
    if (char === "*") source += ".*";
    else if (char === "?") source += ".";
    else if (char === "[") {
      const close = pattern.indexOf("]", at + 2);
      if (close < 0) {
        source += "\\[";
        continue;
      }
      let set = pattern.slice(at + 1, close).replaceAll("\\", "\\\\");
      if (set.startsWith("!")) set = `^${set.slice(1)}`;
      else if (set.startsWith("^")) set = `\\${set}`;
      source += `[${set}]`;
      at = close;
    } else source += char.replace(/[.+^${}()|\\/\]]/g, "\\$&");
  }
  return new RegExp(`^${source}$`, "s");
}

function entriesOf(dir: string): string[] {
  try {
    return readdirSync(dir);
  } catch {
    return [];
  }
}

function subdirectories(dir: string, into: string[]): void {
  into.push(dir);
  for (const name of entriesOf(dir)) {
    const path = join(dir, name);
    if (lstatSync(path, { throwIfNoEntry: false })?.isDirectory()) subdirectories(path, into);
  }
}

function select(dir: string, parts: readonly string[], at: number, found: Set<string>): void {
  const part = parts[at];
  if (part === undefined) {
    found.add(dir);
    return;
  }
  const last = at === parts.length - 1;
  if (part === "**") {
    const dirs: string[] = [];
    subdirectories(dir, dirs);
    for (const sub of dirs) select(sub, parts, at + 1, found);
    return;
  }
  if (!/[*?[]/.test(part)) {
    const path = join(dir, part);
    if (last ? existsSync(path) : isDir(path)) select(path, parts, at + 1, found);
    return;
  }
  const matcher = fnmatch(part);
  for (const name of entriesOf(dir)) {
    const path = join(dir, name);
    if (matcher.test(name) && (last || isDir(path))) select(path, parts, at + 1, found);
  }
}

export function glob(root: string, pattern: string): string[] {
  if (!isDir(root)) return [];
  const found = new Set<string>();
  select(
    root,
    pattern.split("/").filter((part) => part !== "" && part !== "."),
    0,
    found
  );
  return sortedPaths(found);
}

export function rglob(root: string, pattern: string): string[] {
  return glob(root, `**/${pattern}`);
}

function copystat(source: string, dest: string): void {
  const info = statSync(source);
  chmodSync(dest, info.mode & 0o7777);
  utimesSync(dest, info.atime, info.mtime);
}

function copy2(source: string, dest: string): void {
  copyFileSync(source, dest);
  copystat(source, dest);
}

export function copytree(
  source: string,
  dest: string,
  ignore: ((dir: string, names: string[]) => Iterable<string>) | null = null,
  dirsExistOk = false
): string {
  const names = readdirSync(source);
  const ignored = new Set(ignore === null ? [] : ignore(source, names));
  if (!dirsExistOk && existsSync(dest)) {
    throw new OSError(17, `File exists: ${reprString(dest)}`);
  }
  mkdirSync(dest, { recursive: true });
  const errors: string[][] = [];
  for (const name of names) {
    if (ignored.has(name)) continue;
    const from = join(source, name);
    const to = join(dest, name);
    try {
      if (isDir(from)) copytree(from, to, ignore, dirsExistOk);
      else copy2(from, to);
    } catch (error) {
      errors.push([from, to, String(error instanceof Error ? error.message : error)]);
    }
  }
  copystat(source, dest);
  if (errors.length > 0) throw new Error(repr(errors));
  return dest;
}

export function shellQuote(text: string): string {
  if (text === "") return "''";
  if (!/[^\w@%+=:,./-]/.test(text)) return text;
  return `'${text.replaceAll("'", `'"'"'`)}'`;
}

interface RowClock {
  overran: Error | null;
  readonly waiters: Set<() => void>;
}

const rowClock = new AsyncLocalStorage<RowClock>();

async function pause<T>(
  promise: Promise<T>,
  seconds: number | null
): Promise<{ done: true; value: T } | { done: false }> {
  const clock = rowClock.getStore();
  if (clock?.overran) throw clock.overran;
  const outcome = Promise.withResolvers<{ done: true; value: T } | { done: false }>();
  let timer: Timer | undefined;
  const alarmed = (): void => outcome.reject(clock?.overran);
  clock?.waiters.add(alarmed);
  if (seconds !== null) {
    timer = setTimeout(() => outcome.resolve({ done: false }), Math.max(0, seconds * 1000));
  }
  promise.then(
    (value) => outcome.resolve({ done: true, value }),
    (error: unknown) => outcome.reject(error)
  );
  try {
    return await outcome.promise;
  } finally {
    clearTimeout(timer);
    clock?.waiters.delete(alarmed);
  }
}

const never = new Promise<never>(() => {});

export async function sleep(seconds: number): Promise<void> {
  await pause(never, seconds);
}

export async function alarm<T>(
  seconds: number,
  reason: string,
  body: () => Promise<T>
): Promise<T> {
  const clock: RowClock = { overran: null, waiters: new Set() };
  const row = rowClock.run(clock, body);
  const fired = Promise.withResolvers<never>();
  const timer = setTimeout(() => {
    clock.overran = new TimeoutError(reason);
    for (const wake of [...clock.waiters]) wake();
    fired.reject(clock.overran);
  }, seconds * 1000);
  try {
    return await Promise.race([row, fired.promise]);
  } finally {
    clearTimeout(timer);
    row.catch(() => undefined);
  }
}

export class Gate {
  private flag = false;
  private readonly waiters = new Set<() => void>();

  set(): void {
    this.flag = true;
    for (const wake of [...this.waiters]) wake();
    this.waiters.clear();
  }

  clear(): void {
    this.flag = false;
  }

  isSet(): boolean {
    return this.flag;
  }

  async wait(seconds: number | null = null): Promise<boolean> {
    if (this.flag) return true;
    const woken = Promise.withResolvers<void>();
    this.waiters.add(woken.resolve);
    try {
      return (await pause(woken.promise, seconds)).done;
    } finally {
      this.waiters.delete(woken.resolve);
    }
  }
}

export class Child {
  returncode: number | null = null;
  readonly exited: Promise<number>;

  constructor(readonly proc: Subprocess) {
    this.exited = proc.exited.then(() => {
      const signal = proc.signalCode;
      this.returncode = signal ? -(osConstants.signals[signal] ?? 0) : (proc.exitCode ?? 0);
      return this.returncode;
    });
  }

  get pid(): number {
    return this.proc.pid;
  }

  poll(): number | null {
    return this.returncode;
  }

  kill(): void {
    if (this.returncode === null) this.proc.kill("SIGKILL");
  }

  async wait(timeout: number | null = null): Promise<number> {
    const outcome = await pause(this.exited, timeout);
    if (!outcome.done) {
      throw new TimeoutExpired(
        `Command '${repr(this.proc.pid)}' timed out after ${repr(timeout)} seconds`
      );
    }
    return outcome.value;
  }
}

export interface Completed {
  returncode: number;
  stdout: Buffer;
  stderr: Buffer;
}

export async function run(
  argv: string[],
  options: { env?: Record<string, string>; cwd?: string; timeout?: number | null } = {}
): Promise<Completed> {
  const proc = Bun.spawn(argv, {
    env: options.env,
    cwd: options.cwd,
    stdin: "inherit",
    stdout: "pipe",
    stderr: "pipe",
  });
  const child = new Child(proc);
  const stdout = new Response(proc.stdout).arrayBuffer();
  const stderr = new Response(proc.stderr).arrayBuffer();
  try {
    await child.wait(options.timeout ?? null);
  } catch (error) {
    child.kill();
    await child.exited;
    await Promise.allSettled([stdout, stderr]);
    if (error instanceof TimeoutExpired) {
      throw new TimeoutExpired(
        `Command '${repr(argv)}' timed out after ${repr(options.timeout)} seconds`
      );
    }
    throw error;
  }
  return {
    returncode: child.returncode ?? 0,
    stdout: Buffer.from(await stdout),
    stderr: Buffer.from(await stderr),
  };
}

export function pins(): Record<string, string> {
  return Object.fromEntries(Object.entries(PINS).map(([version, pin]) => [pin, version]));
}

export function dump(path: string, value: unknown): void {
  writeFileSync(path, `${dumps(value, 2)}\n`);
}

export function records(path: string): Rec[] {
  if (!isFile(path)) return [];
  const result: Rec[] = [];
  for (const raw of splitlines(readFileSync(path), true)) {
    if (raw[raw.length - 1] !== 0x0a) continue;
    try {
      result.push(loads(raw));
    } catch {}
  }
  return result;
}

const NEWLINE = Buffer.from("\n");

export function linesDropping(data: Uint8Array, drop: (record: Rec) => unknown): Buffer {
  return Buffer.concat(
    splitlines(data)
      .filter((line) => !truthy(drop(loads(line))))
      .flatMap((line) => [line, NEWLINE])
  );
}

export function linesWithout(data: Uint8Array, kind: string): Buffer {
  return linesDropping(data, (record) => record.kind === kind);
}

export function modelAnswers(rows: readonly Rec[], after: number): Rec[] {
  return rows.filter(
    (record) => record.kind === "response" && !truthy(record.auxiliary) && record.seq > after
  );
}

export function taken(answer: Rec): boolean {
  return answer.ok === true || answer.code === TAKE_UNRECORDED;
}

export function manifest(root: string): Rec[] {
  return rglob(root, "*")
    .filter(isFile)
    .map((path) => ({
      path: relative(root, path),
      size: statSync(path).size,
      sha256: sha(readFileSync(path)),
    }));
}

export interface Identity {
  pid: number;
  start: string;
  state: string;
  pgrp: string;
  boot: string;
  exe: string | null;
  argv: string[] | null;
}

function procStat(pid: number): string[] {
  const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
  return (stat.slice(stat.lastIndexOf(")") + 1).trim() || "").split(/\s+/);
}

export function identity(pid: number): Identity | null {
  let fields: string[];
  try {
    fields = procStat(pid);
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code;
    if (code === "ENOENT" || code === "ESRCH") return null;
    throw error;
  }
  const found: Identity = {
    pid,
    start: fields[19] ?? "",
    state: fields[0] ?? "",
    pgrp: fields[2] ?? "",
    boot: readFileSync("/proc/sys/kernel/random/boot_id", "utf8").trim(),
    exe: null,
    argv: null,
  };
  try {
    const exe = readlinkSync(`/proc/${pid}/exe`);
    const argv = utf8Strict
      .decode(readFileSync(`/proc/${pid}/cmdline`))
      .split("\0")
      .slice(0, -1);
    found.exe = exe;
    found.argv = argv;
  } catch (error) {
    if (!(error instanceof Error && "code" in error)) throw error;
  }
  return found;
}

export function sameProcess(old: Identity): boolean {
  const now = identity(old.pid);
  return now !== null && now.pid === old.pid && now.start === old.start && now.boot === old.boot;
}

export function parentOf(pid: number): number {
  try {
    const parent = Number.parseInt(procStat(pid)[1] ?? "", 10);
    return Number.isNaN(parent) ? 0 : parent;
  } catch {
    return 0;
  }
}

export function tasksOf(pid: number): number[] {
  try {
    return readdirSync(`/proc/${pid}/task`)
      .map((name) => Number.parseInt(name, 10))
      .sort((a, b) => a - b);
  } catch {
    return [];
  }
}

export interface StraceCall {
  tid: number;
  time: number;
  name: string;
  args: string;
  result: string;
}

export function straceCalls(path: string): StraceCall[] {
  const pending = new Map<string, [string, string]>();
  const calls: StraceCall[] = [];
  const unfinished = " <unfinished ...>";
  for (const line of existsSync(path) ? splitlines(readText(path, "replace")) : []) {
    const found = /^(\d+) +(\d+\.\d+) (.*)$/.exec(line);
    if (!found) continue;
    const tid = found[1] ?? "";
    let at = found[2] ?? "";
    let rest = found[3] ?? "";
    if (rest.endsWith(unfinished)) {
      pending.set(tid, [at, rest.slice(0, -unfinished.length)]);
      continue;
    }
    const resumed = /^<\.\.\. \w+ resumed>(.*)$/.exec(rest);
    if (resumed) {
      const start = pending.get(tid);
      if (start === undefined) continue;
      pending.delete(tid);
      at = start[0];
      rest = start[1] + (resumed[1] ?? "");
    }
    const cut = rest.lastIndexOf(") = ");
    if (cut < 0) continue;
    const call = /^(\w+)\((.*)$/s.exec(rest.slice(0, cut));
    if (call) {
      calls.push({
        tid: Number.parseInt(tid, 10),
        time: Number.parseFloat(at),
        name: call[1] ?? "",
        args: call[2] ?? "",
        result: rest.slice(cut + 4),
      });
    }
  }
  return calls;
}

function fionread(fd: number): number {
  const count = new Uint32Array(1);
  if (libc.ioctl(fd, FIONREAD, ptr(count)) !== 0) throw lastOSError();
  return count[0] ?? 0;
}

export function peekPipe(path: string): [Buffer, number, number] {
  const source = openSync(path, constants.O_RDONLY | constants.O_NONBLOCK);
  const [read, write] = pipe2(O_CLOEXEC | constants.O_NONBLOCK);
  try {
    const before = fionread(source);
    const copied = before ? tee(source, write, before, SPLICE_F_NONBLOCK) : 0;
    if (copied < 0) throw lastOSError();
    const data = Buffer.alloc(copied);
    let got = 0;
    while (got < copied) got += readSync(read, data, got, copied - got, null);
    const after = fionread(source);
    return [data, before, after];
  } finally {
    closeSync(source);
    closeSync(read);
    closeSync(write);
  }
}

export async function waitFor<T>(
  predicate: () => T | Promise<T>,
  label: string,
  seconds = 45
): Promise<Exclude<T, null | undefined | false | 0 | "">> {
  const end = monotonic() + seconds;
  while (monotonic() < end) {
    const result = await predicate();
    if (truthy(result)) return result as Exclude<T, null | undefined | false | 0 | "">;
    await sleep(0.025);
  }
  throw new TimeoutError(label);
}

export function userTexts(body: Rec): Json[] {
  const texts: Json[] = [];
  for (const message of get(body, "messages", [])) {
    if (get(message, "role") !== "user") continue;
    const content = get(message, "content");
    if (typeof content === "string") texts.push(content);
    else {
      for (const block of content)
        if (get(block, "type") === "text") texts.push(get(block, "text"));
    }
  }
  return texts;
}

export class Wire {
  private buffered = Buffer.alloc(0);
  private ended = false;
  private closed = false;
  private failure: Error | null = null;
  private readonly changed = new Set<() => void>();

  private constructor(private readonly socket: Socket) {
    socket.on("data", (chunk: Buffer) => {
      this.buffered = Buffer.concat([this.buffered, chunk]);
      this.notify();
    });
    socket.on("end", () => this.finish(null));
    socket.on("close", () => this.finish(null));
    socket.on("error", (error) => this.finish(error));
  }

  private finish(error: Error | null): void {
    this.failure ??= error;
    this.ended = true;
    this.notify();
  }

  private notify(): void {
    for (const wake of [...this.changed]) wake();
    this.changed.clear();
  }

  private async change(seconds: number): Promise<void> {
    const woken = Promise.withResolvers<void>();
    this.changed.add(woken.resolve);
    try {
      await pause(woken.promise, seconds);
    } finally {
      this.changed.delete(woken.resolve);
    }
  }

  static async open(path: string, first: unknown): Promise<Wire> {
    const socket = connect({ path });
    const wire = new Wire(socket);
    const connected = Promise.withResolvers<void>();
    socket.once("connect", () => connected.resolve());
    socket.once("error", connected.reject);
    if (!(await pause(connected.promise, 55)).done) {
      socket.destroy();
      throw new TimeoutError("timed out");
    }
    await wire.send(first);
    return wire;
  }

  async send(value: unknown): Promise<void> {
    if (this.closed) throw new OSError(9, "Bad file descriptor");
    const written = Promise.withResolvers<void>();
    this.socket.write(`${dumps(value)}\n`, (error) =>
      error ? written.reject(error) : written.resolve()
    );
    await pause(written.promise, null);
  }

  async readline(timeout = 55): Promise<Buffer> {
    if (this.closed) throw new Error("I/O operation on closed file.");
    const end = monotonic() + timeout;
    for (;;) {
      const newline = this.buffered.indexOf(0x0a);
      if (newline >= 0) {
        const line = this.buffered.subarray(0, newline + 1);
        this.buffered = this.buffered.subarray(newline + 1);
        return line;
      }
      if (this.failure !== null) throw this.failure;
      if (this.ended) {
        const rest = this.buffered;
        this.buffered = Buffer.alloc(0);
        return rest;
      }
      const left = end - monotonic();
      if (left <= 0) throw new TimeoutError("timed out");
      await this.change(left);
    }
  }

  async read(timeout = 55): Promise<Rec> {
    const raw = await this.readline(timeout);
    require(raw.length, "inbox closed without an answer");
    return loads(raw);
  }

  async ready(seconds: number): Promise<boolean> {
    const end = monotonic() + seconds;
    while (this.buffered.length === 0 && !this.ended) {
      const left = end - monotonic();
      if (left <= 0) return false;
      await this.change(left);
    }
    return true;
  }

  close(): void {
    if (this.closed) return;
    this.closed = true;
    this.socket.destroy();
    this.finish(null);
  }
}

class Provider {
  constructor(private readonly c: Case) {}

  handle(request: Request): Response | Promise<Response> {
    const url = new URL(request.url);
    const path = url.pathname + url.search;
    if (request.method === "GET") return this.doGet(request.method, path);
    if (request.method === "POST") return this.doPost(request, path);
    return new Response(`Unsupported method (${repr(request.method)})`, { status: 501 });
  }

  private other(method: string, path: string, raw: Uint8Array): void {
    const c = this.c;
    const item = { method, path, generation: c.gen, request_sha256: sha(raw) };
    c.others.push(item);
    c.event("provider_other", item);
  }

  private doGet(method: string, path: string): Response {
    this.other(method, path, new Uint8Array());
    const body = path.split("?")[0] === "/v1/me" ? '{"id":"cf-account"}' : '{"data":[]}';
    return this.reply(Buffer.from(body), "application/json");
  }

  private reply(body: Uint8Array<ArrayBuffer>, contentType: string): Response {
    return new Response(body, {
      status: 200,
      headers: { "Content-Type": contentType, "Content-Length": String(body.length) },
    });
  }

  private async doPost(request: Request, path: string): Promise<Response> {
    const c = this.c;
    const raw = Buffer.from(await request.arrayBuffer());
    const route = path.split("?")[0] ?? "";
    if (route.includes("count_tokens") || route.includes("count-tokens")) {
      this.other(request.method, path, raw);
      return this.reply(Buffer.from('{"input_tokens":100}'), "application/json");
    }
    if (
      !(
        route.endsWith("/v1/messages") ||
        route.endsWith(":rawPredict") ||
        route.endsWith(":streamRawPredict")
      )
    ) {
      this.other(request.method, path, raw);
      return this.reply(Buffer.from("{}"), "application/json");
    }
    const body: Rec = loads(raw.length > 0 ? raw : "{}");
    const number = c.requests.length + 1;
    const item = {
      number,
      generation: c.gen,
      path,
      body,
      request_b64: raw.toString("base64"),
      request_sha256: sha(raw),
    };
    c.requests.push(item);
    c.event("provider_request", item);
    const messages = get(body, "messages", []);
    const content = truthy(messages) ? get(messages[messages.length - 1], "content", "") : "";
    const last = dumps(content);
    const toolResult =
      Array.isArray(content) && content.some((block) => get(block, "type") === "tool_result");
    const main = truthy(get(body, "tools"));
    const ownGate = c.ownGate;
    if (ownGate !== null && main && last.includes("task-notification")) {
      c.event("provider_own_turn_waiting", { number });
      await ownGate.wait(90);
    }
    const gate = c.responseGate;
    if (gate !== null) {
      c.event("provider_waiting", { number });
      if (!(await gate.wait(90))) {
        c.event("provider_wait_expired", { number });
        return never;
      }
    }
    const fold = c.foldTool > 0 && main;
    if (fold) c.foldTool -= 1;
    const heldTurn = c.bgHold && main && !fold && !toolResult;
    if (heldTurn) c.bgHold = false;
    if (toolResult && c.holdToolResult && !fold) {
      c.event("tool_result_waiting", { number });
      await c.toolGate.wait(90);
    }
    if (main && truthy(c.answerDelay)) {
      await sleep(
        last.includes("task-notification") && truthy(c.ownTurnDelay)
          ? c.ownTurnDelay
          : c.answerDelay
      );
    }
    if (main && c.slow !== null && last.includes(c.slow[0]) && !toolResult) {
      c.event("provider_slow", { number, seconds: c.slow[1] });
      await sleep(c.slow[1]);
    }
    let blocks: Rec[] = [
      { type: "text", text: main && c.answerWords ? `CF_ANSWER_${number}` : "CRASH_FIXTURE_ACK" },
    ];
    let reason = "end_turn";
    let kind = main ? "text" : raw.includes('"output_config"') ? "title" : "side";
    const tools = ((get(body, "tools") || []) as Rec[]).map((tool) => get(tool, "name"));
    if (main && c.longTool !== null && last.includes(c.longTool[0]) && !toolResult) {
      blocks = [
        {
          type: "tool_use",
          id: `toolu_${number}`,
          name: "Bash",
          input: {
            command: `bun -e 'await Bun.sleep(${c.longTool[1]} * 1000)'; printf CF_LONG_DONE`,
            description: "Keep the turn in a long tool call",
          },
        },
      ];
      reason = "tool_use";
      kind = "long_tool";
    } else if (main && last.includes("CF_CHILD_WORK") && !toolResult) {
      kind = "child";
    } else if (
      main &&
      c.spawn !== null &&
      c.spawn !== "" &&
      last.includes(c.spawn) &&
      !toolResult
    ) {
      blocks = [
        {
          type: "tool_use",
          id: `toolu_${number}`,
          name: tools.includes("Agent") ? "Agent" : "Task",
          input: {
            description: "Crash fixture child",
            prompt: "CF_CHILD_WORK. Reply CF_CHILD_DONE.",
            subagent_type: "general-purpose",
          },
        },
      ];
      reason = "tool_use";
      kind = "spawn";
    } else if (main && c.background && last.includes("CF_START_BG") && !toolResult) {
      blocks = [
        {
          type: "tool_use",
          id: `toolu_${number}`,
          name: "Bash",
          input: {
            command: "sleep 3; printf CF_BG_DONE",
            description: "Trigger a native self-started background turn",
            run_in_background: true,
          },
        },
      ];
      if (c.secondBg) {
        blocks.push({
          type: "tool_use",
          id: `toolu_${number}_second`,
          name: "Bash",
          input: {
            command: "sleep 8; printf CF_BG_SECOND_DONE",
            description: "A second background task",
            run_in_background: true,
          },
        });
      }
      reason = "tool_use";
      kind = "background";
    } else if (fold) {
      blocks = [
        {
          type: "tool_use",
          id: `toolu_${number}`,
          name: "Bash",
          input: {
            command: `sleep ${c.foldSleep}; printf CF_FOLD_STEP`,
            description: "Keep self-started turn open for native queued_command fold",
          },
        },
      ];
      reason = "tool_use";
      kind = "fold_tool";
    } else if (heldTurn) {
      blocks = [
        {
          type: "tool_use",
          id: `toolu_${number}`,
          name: "Bash",
          input: {
            command: "bun -e 'await Bun.sleep(30 * 1000)'; printf CF_BG_STEP",
            description: "Keep the self-started background turn in a tool call",
          },
        },
      ];
      reason = "tool_use";
      kind = "background_hold";
    } else if (main && c.tool && last.includes(c.token) && !toolResult) {
      const command = `printf '%s\\n' ${shellQuote(c.token)} >> ${shellQuote(join(c.d, "effects"))}`;
      blocks = [
        {
          type: "tool_use",
          id: `toolu_${number}`,
          name: "Bash",
          input: { command, description: "Append the crash fixture effect witness" },
        },
      ];
      reason = "tool_use";
      kind = "effect";
    }
    const mid =
      main && c.unnamed !== null && c.unnamed !== "" && last.includes(c.unnamed) && !toolResult
        ? ""
        : `msg_fixture_${number}`;
    const model = get(body, "model", "claude-sonnet-4-5");
    const start = {
      id: mid,
      type: "message",
      role: "assistant",
      model,
      content: [],
      stop_reason: null,
      stop_sequence: null,
      usage: { input_tokens: 100, output_tokens: 0 },
    };
    const events: [string, Rec][] = [["message_start", { type: "message_start", message: start }]];
    blocks.forEach((block, index) => {
      const beginning =
        block.type === "text" ? { type: "text", text: "" } : { ...block, input: {} };
      const delta =
        block.type === "text"
          ? { type: "text_delta", text: block.text }
          : { type: "input_json_delta", partial_json: dumps(block.input) };
      events.push(
        ["content_block_start", { type: "content_block_start", index, content_block: beginning }],
        ["content_block_delta", { type: "content_block_delta", index, delta }],
        ["content_block_stop", { type: "content_block_stop", index }]
      );
    });
    events.push(
      [
        "message_delta",
        {
          type: "message_delta",
          delta: { stop_reason: reason, stop_sequence: null },
          usage: { output_tokens: 10 },
        },
      ],
      ["message_stop", { type: "message_stop" }]
    );
    const stream = truthy(get(body, "stream"));
    const answer = stream
      ? events.map(([event, value]) => `event: ${event}\ndata: ${dumps(value)}\n\n`).join("")
      : dumps({ ...start, content: blocks, stop_reason: reason });
    c.responses.push({ number, generation: c.gen, kind, message_id: mid });
    c.event("provider_response_begin", {
      number,
      bytes: answer.length,
      sha256: sha(Buffer.from(answer)),
      response_b64: Buffer.from(answer).toString("base64"),
      response_kind: kind,
      message_id: mid,
    });
    const stall = c.stall;
    if (stall !== null && main && stream && last.includes(stall[0]) && !toolResult) {
      const count = stall[2] ?? 1;
      const first = answer
        .split("\n\n")
        .slice(0, count)
        .map((chunk) => `${chunk}\n\n`)
        .join("");
      let gone = false;
      const body = new ReadableStream<Uint8Array>({
        start: async (controller) => {
          controller.enqueue(Buffer.from(first));
          c.event("provider_stalled", { number, events: count });
          await stall[1].wait(120);
          if (gone) {
            c.event("provider_response_disconnected", { number });
            return;
          }
          controller.enqueue(Buffer.from(answer.slice(first.length)));
          controller.close();
          c.event("provider_response_sent", { number });
        },
        cancel: () => {
          gone = true;
        },
      });
      return new Response(body, { status: 200, headers: { "Content-Type": "text/event-stream" } });
    }
    const response = this.reply(
      Buffer.from(answer),
      stream ? "text/event-stream" : "application/json"
    );
    c.event("provider_response_sent", { number });
    return response;
  }
}

const HELD_READER =
  "a release bridge reads Claude Code's stdout at once and its journal's syncs end at once, so no outside act " +
  "keeps the bridge from acting on Claude Code's lines while they are written";
export const SEAM_ROWS: Record<string, readonly [string, string]> = {
  "unread-own": [
    "arm_pipe, snapshot_pipe",
    "the held reader keeps Claude Code's whole turn unread in the stdout pipe at the " +
      `kill, as a hand-over record waiting for its sync holds the bridge's loop; ${HELD_READER}`,
  ],
  "unsynced-effect": [
    "fail_evidence, hold_evidence",
    "the journal's syncs fail, then hang, for the records of the turn's rows " +
      "alone while the capture's records are synced: no outside act fails one sync of the journal's file and not another",
  ],
  "native-read-failure": [
    "arm_pipe",
    "the held reader keeps the bridge from recording a take of the echo before the kill, while " +
      `Claude Code's row of the Send exists; ${HELD_READER}`,
  ],
  "fold-attachment": [
    "arm_pipe",
    "the held reader keeps the fold's lines unread, so the journal holds no take or output of it " +
      `at the kill; ${HELD_READER}`,
  ],
  "background-response": [
    "arm_pipe, snapshot_pipe",
    "the held reader keeps the bridge from seeing Claude Code's own turn begin, " +
      `so it hands the Send over while that turn waits for its model; ${HELD_READER}`,
  ],
  "capture-off-managed": [
    "CF_MANAGED_DIR",
    "Claude Code reads managed settings from /etc/claude-code, which the build Job " +
      "runs as uid 1000 and cannot write; a guest with root reaches the fault on the released bridge",
  ],
  "abandoned-response-relaunch": [
    "hold_response, release_response",
    "the sync of the answer's record must still be in flight " +
      "when Claude Code exits, and a release bridge's sync ends long before any outside kill can be placed in it",
  ],
  "abandoned-response-fresh": [
    "hold_response, release_response",
    "the sync of the answer's record must still be in flight when " +
      "Claude Code exits, and a release bridge's sync ends long before any outside kill can be placed in it",
  ],
  "durable-take-loss": [
    "arm_pipe",
    "the held reader stands for a hand-over record waiting for its sync, while the reads of the " +
      `transcript that take the frame from its row run; ${HELD_READER}`,
  ],
  "durable-take-unread": [
    "arm_pipe",
    "durable-take-loss's cut with every read of the transcript failing until 5 s after the frame's " +
      `bound has marked it undecided; ${HELD_READER}`,
  ],
  "durable-take-unread-agent": [
    "arm_pipe",
    "durable-take-unread's cut on an agent's message, which no owed mark keeps once undecided; " +
      HELD_READER,
  ],
  "durable-take-stalled": [
    "arm_pipe",
    "durable-take-loss's cut with the transcript's read stalled until the frame's bound has marked " +
      `it undecided; ${HELD_READER}`,
  ],
  "failed-read-take": ["arm_pipe", `durable-take-loss's cut; ${HELD_READER}`],
  "surviving-descendant": [
    "arm_pipe, snapshot_pipe",
    "the held reader keeps the turn's take and output records from being " +
      `written while the turn runs; ${HELD_READER}`,
  ],
  "surviving-subagent": [
    "arm_pipe",
    "the held reader keeps the turn's take and output records from being written while the " +
      `turn runs; ${HELD_READER}`,
  ],
  "refused-fold": [
    "arm_pipe, snapshot_pipe",
    "the held reader keeps P1's lines and the drop unread, so the journal holds no " +
      `record of them at the kill; ${HELD_READER}`,
  ],
  "refused-fold-identical": [
    "arm_pipe",
    "the held reader keeps P1's lines and the drop unread, so the journal holds no record " +
      `of them at the kill; ${HELD_READER}`,
  ],
  "taken-before-answer": [
    "hold_after_take",
    "the bridge answers a take in the journal writer's pass that appended its record, " +
      "so no outside act places a kill after the store holds the take and before the answer",
  ],
  "taken-incomplete-failed": [
    "fail_evidence_after_take",
    "the take's sync commits and every later sync of the turn's records " +
      "fails while the capture's records are synced: Claude Code shows its echo and its first answer line back " +
      "to back, so no outside kill falls between the take and the output record, and no outside act fails one " +
      "sync of the journal's file and not another",
  ],
  "taken-incomplete-held": [
    "hold_evidence_after_take",
    "the take's sync commits and the next sync of the turn's records is in " +
      "flight at the kill: Claude Code shows its echo and its first answer line back to back, so no outside kill " +
      "falls between the take and the output record, and a release bridge's sync ends long before any outside " +
      "kill can be placed in it",
  ],
  "stop-check-send": [
    "CF_COPY_STDOUT",
    "the row asserts on each pin by the stopped step's result line, which only Claude Code's stdout " +
      "holds, and a release bridge keeps no copy of that stdout",
  ],
};

export interface Args {
  out: string;
  version: string;
  head: string;
  native: string;
  bridge: string;
  legion: string;
  keeper: string;
  strace: string | null;
  pluginRoot: string;
  bun: string;
  sessionDsnFile: string;
  envoyUrl: string;
  envoyTokenFile: string;
  natsUrl: string;
  controls: Map<string, readonly [string, string]>;
  bridgeSha256: string;
  legionSha256: string;
}

export function transcriptAt(c: Case): string {
  return join(
    c.config,
    "projects",
    realpathSync(join(c.d, "cwd")).replace(/[^A-Za-z0-9]/gu, "-"),
    `${c.sid}.jsonl`
  );
}

export function shmCopy(c: Case): string {
  return join(SHM, `cf-${c.sid}.jsonl`);
}

function format(template: string, values: Record<string, string>): string {
  return template.replace(/\{\{|\}\}|\{([^{}]*)\}|[{}]/g, (found, field: string | undefined) => {
    if (found === "{{") return "{";
    if (found === "}}") return "}";
    if (field === undefined)
      throw new Error(`ValueError: Single '${found}' encountered in format string`);
    const value = values[field];
    if (value === undefined) throw new Error(`KeyError: ${repr(field)}`);
    return value;
  });
}

export class Case {
  readonly d: string;
  readonly sid = randomUUID();
  uuid = randomUUID();
  message = randomUUID();
  token: string;
  frame: Rec;
  readonly config: string;
  readonly mode: string;
  genMode: string;
  readonly genModes = new Map<number, string>();
  readonly prompt: string;
  readonly tmp: string;
  readonly server: Server<undefined>;
  readonly requests: Rec[] = [];
  readonly responses: Rec[] = [];
  readonly others: Rec[] = [];
  gen = -1;
  p: Child | null = null;
  keeper: Child | null = null;
  native: Identity | null = null;
  responseGate: Gate | null = null;
  readonly toolGate = new Gate();
  holdToolResult = false;
  tool = false;
  background = false;
  foldTool = 0;
  bgHold = false;
  spawn: string | null = null;
  answerDelay = 0;
  ownTurnDelay = 0;
  longTool: readonly [string, number] | null = null;
  slow: readonly [string, number] | null = null;
  ownGate: Gate | null = null;
  answerWords = false;
  unnamed: string | null = null;
  stall: readonly [string, Gate, number?] | null = null;
  secondBg = false;
  foldSleep = 1;
  env: Record<string, string | null> = {};
  capture = true;
  lastAnswer: Rec | null = null;
  readonly wires: Wire[] = [];
  readonly sent = new Set<unknown>();
  transcript: string | null = null;
  journalRow: Buffer | null = null;
  transcriptRow: Buffer | null = null;
  afterRestore: (() => unknown)[] = [];
  nativeArgs: string[] = [];
  readonly appended = new Map<number, Map<number, Rec>>();
  readonly restoredSeq = new Map<number, number>();
  traced: boolean | "stdio" = false;
  traceFile: string | null = null;
  readonly result: Rec;
  g!: string;
  inboxtmp!: string;
  inbox!: string;
  baseline!: string;
  private outfile = -1;
  private errfile = -1;
  private watcher: Promise<void> | null = null;
  private readonly daemons = new Set<RowClock>();

  constructor(
    readonly args: Args,
    name: string
  ) {
    this.d = join(args.out, name);
    mkdirSync(this.d);
    this.token = `CF_${this.uuid.replaceAll("-", "")}`;
    this.frame = {
      id: `delivery-${this.uuid}`,
      uuid: this.uuid,
      message: this.message,
      content: this.token,
      take_receipts: true,
    };
    this.config = join(this.d, "config");
    mkdirSync(this.config);
    for (const dir of ["home", "cwd"]) mkdirSync(join(this.d, dir));
    const seam = Object.hasOwn(SEAM_ROWS, name) ? SEAM_ROWS[name] : undefined;
    this.mode = seam === undefined ? "release" : "seam";
    this.genMode = this.mode;
    this.prompt = join(this.d, "prompt.txt");
    writeFileSync(this.prompt, "You are a Legion phase worker under the crash-recovery fixture.\n");
    if (args.pluginRoot) {
      dump(join(this.d, "mcp.json"), {
        mcpServers: {
          legion: {
            command: args.bun,
            args: [join(args.pluginRoot, "dist", "envoy-channel.js")],
            env: { CLAUDE_PLUGIN_DATA: join(this.config, "envoy-plugin-data") },
          },
        },
      });
    }
    this.tmp = mkdtempSync(join(environ("TMPDIR"), "cf-"));
    const provider = new Provider(this);
    this.server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      idleTimeout: 0,
      fetch: (request) => provider.handle(request),
    });
    this.result = {
      name,
      native: args.version,
      source: args.head,
      sid: this.sid,
      attempt: this.uuid,
      delivery: this.frame.id,
      mode: this.mode,
      generations: [],
      controls: [],
      facts: {},
      seams: [],
    };
    if (seam !== undefined) {
      Object.assign(this.result, {
        bridge: "bridge.test",
        seam: seam[0],
        why_no_release_path: seam[1],
      });
    } else this.result.bridge = "legion claude-bridge";
  }

  event(event: string, fields: Rec = {}): void {
    const record = {
      event,
      generation: this.gen,
      mono_ns: monotonicNs(),
      wall_ns: timeNs(),
      ...fields,
    };
    const fd = openSync(join(this.d, "timeline.jsonl"), "a");
    try {
      writeSync(fd, `${dumps(record)}\n`);
      fsyncSync(fd);
    } finally {
      closeSync(fd);
    }
  }

  fact(fields: Rec): void {
    Object.assign(this.result.facts, fields);
    this.event("fact", fields);
  }

  stderr(generation: number | null = null): string {
    const path = join(this.d, `g${generation ?? this.gen}.stderr`);
    return existsSync(path) ? readText(path, "replace") : "";
  }

  seam(name: string): void {
    setup(this.genMode === "seam", `a release generation used the helper seam ${name}`);
    if (!this.result.seams.includes(name)) this.result.seams.push(name);
  }

  daemon(work: () => unknown): void {
    const clock: RowClock = { overran: null, waiters: new Set() };
    this.daemons.add(clock);
    rowClock
      .run(clock, async () => work())
      .catch((error: unknown) => {
        if (error !== clock.overran) console.error("Exception in a daemon of the row:", error);
      })
      .finally(() => this.daemons.delete(clock));
  }

  keeperEnv(act: string, fields: Rec = {}): Record<string, string> {
    const env: Record<string, string> = {
      PATH: environ("PATH"),
      HOME: join(this.d, "home"),
      TMPDIR: environ("TMPDIR"),
      CRASH_FIXTURE_KEEPER: act,
      CF_KEEPER_SESSION: this.sid,
      CF_KEEPER_CONFIG: this.config,
      CF_KEEPER_DSN_FILE: this.args.sessionDsnFile,
    };
    for (const [key, value] of Object.entries(fields))
      env[`CF_KEEPER_${key.toUpperCase()}`] = String(value);
    return env;
  }

  async row(path: string): Promise<Buffer | null> {
    const out = join(this.tmp, "row-read");
    rmSync(out, { force: true });
    const done = await run([this.args.keeper], {
      env: this.keeperEnv("read", { path, out }),
      timeout: 60,
    });
    setup(
      done.returncode === 0,
      `reading the row of ${path} failed: ${utf8Replace.decode(done.stderr)}`
    );
    return existsSync(out) ? readFileSync(out) : null;
  }

  async putRow(path: string, data: Uint8Array): Promise<void> {
    const source = join(this.tmp, "row-put");
    writeFileSync(source, data);
    const done = await run([this.args.keeper], {
      env: this.keeperEnv("put", { path, in: source }),
      timeout: 60,
    });
    setup(
      done.returncode === 0,
      `writing the row of ${path} failed: ${utf8Replace.decode(done.stderr)}`
    );
    this.event("row_put", { path, bytes: data.length, sha256: sha(data) });
  }

  async freshWorkspace(): Promise<void> {
    renameSync(this.config, join(this.d, `g${this.gen - 1}.config`));
    copytree(join(this.d, "launch-config"), this.config);
    for (const [path, data] of [
      [this.journal, this.journalRow],
      [this.transcript, this.transcriptRow],
    ] as const) {
      if (data !== null) await this.putRow(String(path), data);
    }
    this.journalRow = this.transcriptRow = null;
  }

  async keptWorkspace(): Promise<void> {
    for (const [path, data] of [
      [this.journal, this.journalRow],
      [this.transcript, this.transcriptRow],
    ] as const) {
      if (data !== null) {
        writeFileSync(String(path), data);
        await this.putRow(String(path), data);
      }
    }
    this.journalRow = this.transcriptRow = null;
  }

  async startKeeper(seed: boolean): Promise<Rec[]> {
    const keeperDir = join(this.g, "keeper");
    mkdirSync(keeperDir);
    const resume = seed ? "" : String(this.transcript);
    const stdout = openSync(join(keeperDir, "keeper.stdout"), "w");
    const stderr = openSync(join(keeperDir, "keeper.stderr"), "w");
    let keeper: Child;
    try {
      keeper = new Child(
        Bun.spawn([this.args.keeper], {
          env: this.keeperEnv("keep", { dir: keeperDir, resume }),
          stdin: "inherit",
          stdout,
          stderr,
          detached: true,
        })
      );
    } finally {
      closeSync(stdout);
      closeSync(stderr);
    }
    this.keeper = keeper;
    await waitFor(
      () => {
        setup(
          keeper.poll() === null,
          `the keeper exited before its restore was done: ${readText(join(keeperDir, "keeper.stderr"), "replace")}`
        );
        return existsSync(join(keeperDir, "ready"));
      },
      "the launcher's restore",
      60
    );
    const restored = manifest(this.config);
    this.event("launcher_restore", { resume, files: restored });
    return restored;
  }

  transcriptPath(): string {
    if (this.transcript === null) {
      const found = glob(join(this.config, "projects"), `*/${this.sid}.jsonl`);
      setup(found.length === 1, `the transcript is not one file: ${reprPaths(found)}`);
      this.transcript = found[0] ?? "";
    }
    return this.transcript;
  }

  async awaitSave(): Promise<void> {
    const whole = readFileSync(this.transcriptPath());
    const data = whole.subarray(0, whole.lastIndexOf(0x0a) + 1);
    const keeper = this.keeper;
    await waitFor(
      async () => {
        setup(
          keeper?.poll() === null,
          `the keeper exited: ${readText(join(this.g, "keeper", "keeper.stderr"), "replace")}`
        );
        const row = await this.row(String(this.transcript));
        return row?.subarray(0, data.length).equals(data) ?? false;
      },
      "the keeper's save of the transcript",
      30
    );
    this.event("transcript_saved", { bytes: data.length, sha256: sha(data) });
  }

  async watchEnvoy(generation: Rec, native: Identity): Promise<void> {
    const script = join(this.args.pluginRoot, "dist", "envoy-channel.js");
    const server = (): Identity | null => {
      for (const name of readdirSync("/proc")) {
        if (!/^\d+$/.test(name)) continue;
        const found = identity(Number(name));
        if (!found?.argv?.includes(script)) continue;
        let at = Number(name);
        for (let step = 0; step < 4; step++) {
          at = parentOf(at);
          if (at === native.pid) return found;
        }
      }
      return null;
    };
    const end = monotonic() + 60;
    while (monotonic() < end && sameProcess(native)) {
      const found = server();
      if (found) {
        generation.envoy = { server: found };
        await sleep(3);
        try {
          const token = readText(this.args.envoyTokenFile).trim();
          const reply = await fetch(`${this.args.envoyUrl}/v1/sessions`, {
            headers: { Authorization: `Bearer ${token}` },
            signal: AbortSignal.timeout(10_000),
          });
          if (!reply.ok) throw new Error(`HTTP Error ${reply.status}: ${reply.statusText}`);
          const sessions = await reply.text();
          generation.envoy.listener_lists_session = sessions.includes(this.sid);
        } catch (error) {
          Object.assign(generation.envoy, {
            listener_lists_session: null,
            listener_error: error instanceof Error ? error.message : String(error),
          });
        }
        this.event("envoy_server", { of_generation: generation.generation, ...generation.envoy });
        return;
      }
      const now = identity(native.pid);
      if (now && now.state === "T") {
        generation.envoy = {
          server: null,
          why: "the native was stopped before it started the claude-envoy server",
        };
        return;
      }
      await sleep(0.2);
    }
    generation.envoy = {
      server: null,
      why: !sameProcess(native)
        ? "the native ended before it started the claude-envoy server"
        : "no claude-envoy server under the native in 60 s",
    };
  }

  async start(
    seed = false,
    control: string | null = null,
    env: Record<string, string | null> | null = null,
    relaunch = false,
    envoy = true,
    mode: string | null = null,
    trace: boolean | "stdio" = false,
    held: string | null = null
  ): Promise<this | Rec> {
    if (this.native !== null) {
      require(!sameProcess(
        this.native
      ), "an earlier native process still lives at the replacement start");
    }
    this.gen += 1;
    this.genMode = mode || this.mode;
    this.genModes.set(this.gen, this.genMode);
    this.g = join(this.tmp, `g${this.gen}`);
    mkdirSync(this.g);
    this.inboxtmp = join(this.g, "t");
    mkdirSync(this.inboxtmp);
    if (seed) copytree(this.config, join(this.d, "launch-config"));
    else if (relaunch) await this.keptWorkspace();
    else await this.freshWorkspace();
    const restored = await this.startKeeper(seed);
    const acts: unknown[] = [];
    for (const act of this.afterRestore) acts.push(await act());
    this.afterRestore = [];
    this.restoredSeq.set(
      this.gen,
      Math.max(0, ...records(this.journal).map((record) => record.seq))
    );
    const plugins = [
      this.args.pluginRoot,
      ...["legion", "superpowers", "compound-engineering"].map((plugin) =>
        join(this.args.pluginRoot, "legion", "roles", "implementer", plugin)
      ),
    ];
    const args = [
      this.args.native,
      "-p",
      "--input-format",
      "stream-json",
      "--output-format",
      "stream-json",
      "--verbose",
      "--replay-user-messages",
      "--thinking-display",
      "summarized",
      "--permission-mode",
      "bypassPermissions",
      "--strict-mcp-config",
      "--mcp-config",
      join(this.d, "mcp.json"),
    ];
    for (const plugin of plugins) args.push("--plugin-dir", plugin);
    args.push(
      "--model",
      "claude-sonnet-4-5",
      seed ? "--session-id" : "--resume",
      this.sid,
      "--append-system-prompt-file",
      this.prompt,
      ...this.nativeArgs
    );
    const wanted: Record<string, string | null> = {
      PATH: environ("PATH"),
      SHELL: "/bin/bash",
      TERM: "dumb",
      HOME: join(this.d, "home"),
      TMPDIR: this.inboxtmp,
      CLAUDE_CONFIG_DIR: this.config,
      CLAUDE_CODE_DISABLE_CRON: "1",
      CLAUDE_CODE_RESUME_INTERRUPTED_TURN: "0",
      CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC: "1",
      ANTHROPIC_API_KEY: "DUMMY_LOCAL_ONLY",
      ANTHROPIC_BASE_URL: this.providerUrl,
      LEGION_ROLE: "implementer",
      LEGION_ISSUE: "CRASH-FIXTURE",
      LEGION_CLAUDE_SESSION_ID: this.sid,
      OMP_SESSION_STORAGE: "sql",
      OMP_SESSION_SQL_DSN_FILE: this.args.sessionDsnFile,
      ENVOY_URL: this.args.envoyUrl,
      ENVOY_TOKEN_FILE: this.args.envoyTokenFile,
      ENVOY_NATS_URL: this.args.natsUrl,
    };
    if (this.genMode === "seam") {
      Object.assign(wanted, { CF_ROLE: "bridge", CF_DIR: this.g, CF_ARGV: dumps(args) });
    }
    Object.assign(wanted, this.env, env ?? {});
    const environment: Record<string, string> = {};
    for (const [key, value] of Object.entries(wanted)) {
      if (value !== null && value !== undefined) environment[key] = value;
    }
    for (const seam of ["CF_MANAGED_DIR", "CF_COPY_STDOUT"]) {
      if (seam in environment) this.seam(seam);
    }
    let binary: string;
    let digest: string;
    if (control) {
      const built = this.args.controls.get(`${control}@${this.genMode}`);
      if (built === undefined) throw new Error(`KeyError: ${repr([control, this.genMode])}`);
      [binary, digest] = built;
    } else if (this.genMode === "seam")
      [binary, digest] = [this.args.bridge, this.args.bridgeSha256];
    else [binary, digest] = [this.args.legion, this.args.legionSha256];
    let command =
      this.genMode === "seam"
        ? [binary, "-test.run=^TestCrashFixtureBridge$", "-test.timeout=10m"]
        : [binary, "claude-bridge", "--", ...args];
    this.traced = trace;
    if (trace) {
      setup(this.args.strace, "a traced generation needs --strace");
      this.traceFile = join(this.d, `g${this.gen}.strace`);
      const paths = [transcriptAt(this), "/dev/full", shmCopy(this)];
      command = [
        String(this.args.strace),
        "-f",
        "-qq",
        "-yy",
        "-ttt",
        "-s",
        "4194304",
        "--seccomp-bpf",
        "-o",
        this.traceFile,
        "-e",
        `trace=${TRACED_CALLS}`,
        "-e",
        "signal=none",
        ...paths.flatMap((path) => ["-P", path]),
        ...(trace === "stdio" ? ["--trace-fds=0,1"] : []),
        "--",
        ...command,
      ];
    }
    this.outfile = openSync(join(this.d, `g${this.gen}.stdout`), "w");
    this.errfile = openSync(join(this.d, `g${this.gen}.stderr`), "w");
    const p = new Child(
      Bun.spawn(command, {
        env: environment,
        cwd: join(this.d, "cwd"),
        stdin: "pipe",
        stdout: this.outfile,
        stderr: this.errfile,
        detached: true,
      })
    );
    this.p = p;
    let bridge = identity(p.pid);
    this.event("bridge_spawned", {
      identity: bridge,
      argv: args,
      env: environment,
      control,
      binary_sha256: digest,
      traced: trace,
    });
    if (this.genMode === "seam") {
      await waitFor(() => existsSync(join(this.g, "control.sock")), "helper control socket");
    }
    const launcherRestore = {
      resumed: !seed,
      workspace: relaunch ? "kept" : "fresh",
      files: restored,
      after_restore: acts,
    };
    if (held) {
      const event = await waitFor(
        () =>
          next(
            records(join(this.g, "seams.jsonl")).filter((e) => e.event === held),
            null
          ),
        `the start held at ${held}`,
        60
      );
      this.result.generations.push({
        generation: this.gen,
        mode: this.genMode,
        binary: control || "bridge.test",
        binary_sha256: digest,
        bridge,
        native: null,
        held: event,
        envoy: null,
        launcher_restore: launcherRestore,
      });
      return event;
    }
    this.inbox = await waitFor(
      () => next(glob(this.inboxtmp, "legion-claude-*/inbox.sock"), null),
      "bridge inbox socket"
    );
    const native = await waitFor(() => {
      const found = /\(pid (\d+)\) for session/.exec(this.stderr());
      return found ? identity(Number.parseInt(found[1] ?? "", 10)) : null;
    }, "direct native process identity");
    this.native = native;
    let tracer: Identity | null = null;
    if (trace) {
      tracer = bridge;
      bridge = identity(parentOf(native.pid));
      setup(
        bridge !== null && parentOf(bridge.pid) === tracer?.pid,
        "the bridge is no child of its strace"
      );
    }
    const capture = /capture ([0-9a-f]{32}) forwards/.exec(this.stderr());
    const direct = splitlines(this.stderr()).filter((line) => line.includes("model directly"));
    const name = control || (this.genMode === "seam" ? "bridge.test" : "legion");
    const generation: Rec = {
      generation: this.gen,
      mode: this.genMode,
      binary: name,
      binary_sha256: digest,
      bridge,
      native,
      capture_id: capture ? capture[1] : null,
      capture_off: direct,
      launcher_restore: launcherRestore,
      envoy: null,
      tracer,
    };
    this.result.generations.push(generation);
    this.watcher = this.watchEnvoy(generation, native).catch((error: unknown) => {
      console.error("Exception in the claude-envoy watcher:", error);
    });
    this.event("native_identity", { identity: native, capture_id: capture ? capture[1] : null });
    const exe = native.exe;
    require(exe !== null &&
      exe !== "" &&
      statSync(exe).ino === statSync(this.args.native).ino &&
      statSync(exe).dev ===
        statSync(this.args.native).dev, "bridge child is not the pinned native ELF");
    if (this.capture) require(capture, `the bridge capture did not start: ${direct.join(" | ")}`);
    else require(!capture && truthy(direct), "the bridge started a capture where none may start");
    if (seed) await waitFor(() => this.stderr().includes("seeded session"), "native seed");
    if (envoy) {
      const seen = await waitFor(
        () => generation.envoy,
        "the claude-envoy server under Claude Code",
        75
      );
      setup(
        get(seen, "server"),
        `no claude-envoy server under Claude Code: ${repr(get(seen, "why"))}`
      );
    }
    return this;
  }

  get providerUrl(): string {
    return `http://127.0.0.1:${this.server.port}`;
  }

  get journal(): string {
    return join(this.config, "legion-bridge", `${this.sid}.jsonl`);
  }

  async control(op: string): Promise<Rec> {
    this.seam(op);
    const wire = await Wire.open(join(this.g, "control.sock"), { op });
    let answer: Rec;
    try {
      answer = await wire.read();
    } finally {
      wire.close();
    }
    require(answer.ok, `fault control failed: ${repr(answer)}`);
    return answer;
  }

  async unreadStdout(): Promise<Rec[] | null> {
    this.seam("snapshot_pipe");
    const wire = await Wire.open(join(this.g, "control.sock"), { op: "snapshot_pipe" });
    let answer: Rec;
    try {
      answer = await wire.read();
    } finally {
      wire.close();
    }
    if (!truthy(answer.ok)) return null;
    const data = Buffer.from(get(answer, "data", ""), "base64");
    return splitlines(data, true)
      .filter((line) => line.subarray(-2).equals(Buffer.from("}\n")))
      .map((line) => loads(line));
  }

  newAttempt(marked = true, body: string | null = null, rehand = false): Rec {
    this.uuid = randomUUID();
    this.message = randomUUID();
    this.token = `CF_${this.uuid.replaceAll("-", "")}`;
    this.frame = {
      id: `delivery-${this.uuid}`,
      uuid: this.uuid,
      content: body ? format(body, { token: this.token }) : this.token,
    };
    if (marked) {
      Object.assign(this.frame, { message: this.message, take_receipts: true });
      if (rehand) this.frame.rehand_uuid = true;
    }
    this.event("attempt", { frame: this.frame });
    return this.frame;
  }

  async send(frame: Rec | null = null): Promise<Wire> {
    const line = frame ?? this.frame;
    this.sent.add(get(line, "id"));
    this.event("inbox_delivery", { frame: line });
    const wire = await Wire.open(this.inbox, line);
    this.wires.push(wire);
    return wire;
  }

  async answer(wire: Wire, timeout = 55): Promise<Rec> {
    const answer = await wire.read(timeout);
    this.event("inbox_answer", { answer });
    return answer;
  }

  async idle(): Promise<boolean> {
    const wire = await Wire.open(this.inbox, { kind: "turns", id: "fixture-turns" });
    try {
      return !truthy((await wire.read()).running);
    } finally {
      wire.close();
    }
  }

  snapshots(label: string): string {
    const dest = join(this.d, label);
    mkdirSync(dest);
    const source = join(this.config, "projects");
    if (existsSync(source)) copytree(source, join(dest, "projects"));
    this.event("transcript_snapshot", { label, files: manifest(dest) });
    return dest;
  }

  restoreProjects(snapshot: string, unkept = false): void {
    const main = glob(join(snapshot, "projects"), `*/${this.sid}.jsonl`);
    setup(main.length === 1, `${snapshot} holds no one main transcript: ${reprPaths(main)}`);
    const transcript = main[0] ?? "";
    this.transcriptRow = readFileSync(transcript);
    if (unkept) {
      this.afterRestore.push(() => {
        const placed: string[] = [];
        for (const path of rglob(join(snapshot, "projects"), "*")) {
          if (isFile(path) && path !== transcript) {
            const dest = join(this.config, relative(snapshot, path));
            mkdirSync(dirname(dest), { recursive: true });
            copy2(path, dest);
            placed.push(relative(snapshot, path));
          }
        }
        this.event("unkept_files_placed", { source: snapshot, files: placed });
        return { unkept_files_from: snapshot, files: placed };
      });
    }
    this.event("transcript_restore", { source: snapshot, files: manifest(snapshot), unkept });
  }

  restoreJournal(data: Buffer): void {
    this.journalRow = data;
    this.event("journal_row", { bytes: data.length, sha256: sha(data) });
  }

  nativeRows(root: string | null = null): [string, Rec][] {
    return rglob(join(root ?? this.config, "projects"), `${this.sid}.jsonl`)
      .filter(isFile)
      .flatMap((path) => records(path).map((row): [string, Rec] => [path, row]));
  }

  ownRows(root: string | null = null): Rec[] {
    return this.nativeRows(root)
      .map(([, row]) => row)
      .filter((row) => row.type === "user" && row.uuid === this.uuid);
  }

  own(root: string | null = null): boolean {
    return this.ownRows(root).length > 0;
  }

  commits(generation: number | null = null): Rec[] {
    const g = generation ?? this.gen;
    if ((this.genModes.get(g) ?? this.mode) === "seam") {
      const path =
        g === this.gen && this.p !== null
          ? join(this.g, "seams.jsonl")
          : join(this.d, `g${g}.seams`, "seams.jsonl");
      return records(path).filter(
        (event) => event.event === "sync_committed" && event.phase === "append"
      );
    }
    let seen = this.appended.get(g);
    if (seen === undefined) {
      seen = new Map();
      this.appended.set(g, seen);
    }
    if (g === this.gen && this.p !== null) {
      const restored = this.restoredSeq.get(g);
      for (const record of records(this.journal)) {
        if (restored !== undefined && get(record, "seq", 0) > restored && !seen.has(record.seq)) {
          seen.set(record.seq, record);
        }
      }
    }
    const kept = seen;
    return [{ added: [...kept.keys()].sort((a, b) => a - b).map((seq) => kept.get(seq)) }];
  }

  committed(kind: string, generation: number | null = null, fields: Rec = {}): [number, Rec][] {
    return this.commits(generation).flatMap((event, index) =>
      ((event.added || []) as Rec[])
        .filter(
          (record) =>
            record.kind === kind &&
            Object.entries(fields).every(([key, value]) =>
              isDeepStrictEqual(get(record, key), value)
            )
        )
        .map((record): [number, Rec] => [index, record])
    );
  }

  appendedHandovers(generation: number | null = null): Rec[] {
    return this.committed("handover", generation, { uuid: this.uuid }).map(([, record]) => record);
  }

  restartLines(): string[] {
    return splitlines(this.stderr()).filter(
      (line) =>
        line.includes("the restart") &&
        line.includes(this.uuid) &&
        !line.includes("decides nothing yet")
    );
  }

  foldOf(root: string | null = null): { path: string; row: Rec } | null {
    for (const [path, row] of this.nativeRows(root)) {
      const att: Rec = row.attachment || {};
      if (
        row.type === "attachment" &&
        att.type === "queued_command" &&
        att.source_uuid === this.uuid
      ) {
        return { path, row };
      }
      if (row.type === "user" && (row.mergedSendUuids || []).includes(this.uuid)) {
        return { path, row };
      }
    }
    return null;
  }

  effects(): number {
    const path = join(this.d, "effects");
    if (!existsSync(path)) return 0;
    return splitlines(readText(path)).filter((line) => line === this.token).length;
  }

  private live(): { p: Child; keeper: Child; native: Identity } {
    const { p, keeper, native } = this;
    if (p === null || keeper === null || native === null) {
      throw new TypeError("no generation of the case runs");
    }
    return { p, keeper, native };
  }

  async crash(together = false, stored = true, atOnce = false): Promise<Buffer> {
    if (atOnce) this.transcriptPath();
    else await this.awaitSave();
    const { p, keeper, native } = this.live();
    const last = Math.max(
      0,
      ...this.commits().flatMap((event) => ((event.added || []) as Rec[]).map((r) => r.seq))
    );
    if (stored && !atOnce) {
      await waitFor(
        async () => {
          const rows = splitlines((await this.row(this.journal)) ?? Buffer.alloc(0))
            .filter((line) => line.toString().trim() !== "")
            .map((line) => loads(line));
          return Math.max(0, ...rows.map((row) => row.seq)) >= last;
        },
        "the journal store's append of every committed record",
        30
      );
    }
    const keeperIdentity = identity(keeper.pid);
    keeper.kill();
    await keeper.wait(10);
    this.event("keeper_sigkill", { identity: keeperIdentity });
    const nativeNow = identity(native.pid);
    this.event("bridge_sigkill", { identity: identity(p.pid), native: nativeNow, together });
    if (together || this.traced) {
      process.kill(-p.pid, "SIGKILL");
      this.event("group_sigkill", {
        pgid: p.pid,
        native_in_group: nativeNow !== null && nativeNow.pgrp === String(p.pid),
      });
    } else p.kill();
    await p.wait(10);
    this.event("bridge_reaped", { returncode: p.returncode });
    if (this.traced) {
      const bridge: Identity = this.result.generations.at(-1).bridge;
      await waitFor(
        () => {
          reapNoHang(bridge.pid);
          return !sameProcess(bridge);
        },
        "the traced bridge must be gone before replacement",
        15
      );
    }
    const now = identity(native.pid);
    if (now && now.start === native.start && now.state !== "Z") {
      process.kill(native.pid, "SIGKILL");
      this.event("native_sigkill", { identity: native });
    }
    await waitFor(
      () => {
        const reaped = reapNoHang(native.pid);
        if (reaped !== null && reaped[0] !== 0) {
          this.event("native_reaped", { pid: reaped[0], status: reaped[1] });
        }
        return !sameProcess(native);
      },
      "old native PID/start must be gone before replacement",
      15
    );
    this.event("old_native_gone", { old: native, current: identity(native.pid) });
    const handovers = this.committed("handover").map(([, record]) => record);
    if (this.watcher !== null) await pause(this.watcher, 15);
    const log = this.stderr();
    const generation = this.result.generations.at(-1);
    generation.inbox_turn_watches = {
      subscribed: log.split("turn watch subscribed").length - 1,
      closed_by_fixture: log.split("turn watch fixture-turns closed").length - 1,
    };
    closeSync(this.outfile);
    closeSync(this.errfile);
    for (const wire of this.wires) wire.close();
    this.wires.length = 0;
    this.p = null;
    generation.restart_log = splitlines(this.stderr()).filter((line) =>
      line.includes("the restart")
    );
    generation.native_gone_before_next = identity(native.pid) === null || !sameProcess(native);
    const durable = (await this.row(this.journal)) ?? Buffer.alloc(0);
    const physical = existsSync(this.journal) ? readFileSync(this.journal) : Buffer.alloc(0);
    const atKill: Rec = {
      physical_sha256: sha(physical),
      physical_bytes: physical.length,
      store_sha256: sha(durable),
      store_bytes: durable.length,
    };
    if (this.genMode === "seam") {
      const info = statSync(this.journal, { bigint: true });
      const image = join(this.g, `durable-${info.dev}-${info.ino}.jsonl`);
      atKill.seam_image_sha256 = existsSync(image) ? sha(readFileSync(image)) : null;
    }
    this.event("journal_at_kill", atKill);
    generation.journal_restore = atKill;
    copytree(this.g, join(this.d, `g${this.gen}.seams`), (_, names) =>
      names.filter((name) => name.endsWith(".sock"))
    );
    const foreign = handovers.filter((record) => !this.sent.has(get(record, "id")));
    setup(
      foreign.length === 0,
      `the bridge handed over a frame the fixture did not send: ${dumps(foreign)}`
    );
    return durable;
  }

  async killHeld(): Promise<Buffer> {
    const { p, keeper } = this;
    if (p === null || keeper === null) throw new TypeError("no generation of the case runs");
    keeper.kill();
    await keeper.wait(10);
    process.kill(-p.pid, "SIGKILL");
    await p.wait(10);
    this.event("held_start_killed", { returncode: p.returncode });
    closeSync(this.outfile);
    closeSync(this.errfile);
    this.p = null;
    const durable = (await this.row(this.journal)) ?? Buffer.alloc(0);
    const physical = existsSync(this.journal) ? readFileSync(this.journal) : Buffer.alloc(0);
    this.result.generations.at(-1).journal_restore = {
      physical_sha256: sha(physical),
      physical_bytes: physical.length,
      store_sha256: sha(durable),
      store_bytes: durable.length,
    };
    copytree(this.g, join(this.d, `g${this.gen}.seams`), (_, names) =>
      names.filter((name) => name.endsWith(".sock"))
    );
    return durable;
  }

  async prepare(trace: boolean | "stdio" = false): Promise<void> {
    await this.start(true, undefined, undefined, undefined, undefined, undefined, trace);
    const prime = { id: "prime", uuid: randomUUID(), content: "CRASH_FIXTURE_BASELINE" };
    require((await this.answer(await this.send(prime))).ok, "native baseline not taken");
    await waitFor(() => this.idle(), "baseline turn end");
    this.baseline = this.snapshots("baseline");
  }

  async assertPending(): Promise<Rec> {
    const answer = await this.answer(await this.send());
    this.lastAnswer = answer;
    require(answer.code === "undecided" &&
      !truthy(
        answer.ok
      ), `absent context must remain undecided; actual inbox answer ${repr(answer)}`);
    require(this.appendedHandovers().length ===
      0, "replacement handed absent-context frame over again");
    require(!this.own(), "replacement fabricated an own native row");
    require(records(this.journal).some(
      (r) => r.kind === "undecided" && r.uuid === this.uuid
    ), "no durable undecided mark");
    const decided = records(this.journal).filter(
      (r) => r.kind === "decided" && r.uuid === this.uuid
    );
    require(decided.length === 0, `absent native context was decided: ${dumps(decided)}`);
    return answer;
  }

  acks(): number {
    return this.committed("ack", null, { uuid: this.uuid, of: "settled" }).length;
  }

  async quietReceipts(label: string): Promise<void> {
    const other = await Wire.open(this.inbox, { kind: "receipts", id: label });
    try {
      await waitFor(
        () => this.stderr().includes(`receipts connection ${label} opened`),
        "receipts connection registered"
      );
      let unexpected: Rec | null;
      try {
        unexpected = await other.read(0.5);
      } catch (error) {
        if (!(error instanceof TimeoutError)) throw error;
        unexpected = null;
      }
      require(unexpected ===
        null, `acked ownership receipt was emitted again: ${repr(unexpected)}`);
    } finally {
      other.close();
    }
  }

  async settleOnce(): Promise<Rec> {
    const before = this.acks();
    const wire = await Wire.open(this.inbox, { kind: "receipts", id: "fixture-receipts" });
    let line: Rec;
    let answer: Rec;
    try {
      line = await wire.read();
      this.event("receipt", { line });
      require(isDeepStrictEqual(line, {
        kind: "settled",
        id: this.frame.id,
        uuid: this.uuid,
      }), `wrong exact ownership receipt: ${repr(line)}`);
      answer = await this.answer(await this.send());
      require(taken(
        answer
      ), `authentic restored context did not settle exact attempt: ${repr(answer)}`);
      await wire.send({ kind: "ack", id: this.frame.id, uuid: this.uuid, of: "settled" });
      await waitFor(() => this.acks() > before, "durable receipt ack");
      await this.quietReceipts("after-ack");
      require(await this.idle(), "reconciliation unexpectedly started a native turn");
    } finally {
      wire.close();
    }
    require(this.appendedHandovers().length === 0, "reconciliation rewrote a native frame");
    const takes = this.committed("take", null, { uuid: this.uuid }).map(([, r]) => r);
    require(takes.length > 0 &&
      takes.at(-1)?.evidence === "row", `no durable take from the row: ${dumps(takes)}`);
    const synced = this.committed("decided", null, {
      uuid: this.uuid,
      outcome: "taken",
      row_found: true,
    }).map(([, r]) => r);
    require(synced, "no durable decision that a sync covers the row the take rests on");
    return { receipt: line, redelivery: answer, take: takes.at(-1), row_synced: synced.at(-1) };
  }

  async close(): Promise<void> {
    if (this.p !== null) {
      try {
        await this.crash();
      } catch {
        const p = this.p;
        if (p !== null) {
          process.kill(-p.pid, "SIGKILL");
          await p.wait(10);
        }
      }
    }
    const keeper = this.keeper;
    if (keeper !== null && keeper.poll() === null) {
      keeper.kill();
      await keeper.wait(10);
    }
    this.responseGate?.set();
    this.ownGate?.set();
    this.stall?.[1].set();
    this.toolGate.set();
    for (const clock of [...this.daemons]) {
      clock.overran = new Error("the case closed");
      for (const wake of [...clock.waiters]) wake();
    }
    await this.server.stop(true);
    rmSync(this.tmp, { recursive: true });
  }
}

export function namesTarget(c: Case, record: Rec): boolean {
  return (
    record.uuid === c.uuid ||
    ((record.handovers || []) as Rec[]).some((handover) => handover.uuid === c.uuid)
  );
}

export function coveragePreconditions(
  c: Case,
  durable: Uint8Array,
  response = true,
  take: string | null = null
): Rec {
  const rows: Rec[] = splitlines(durable).map((line) => loads(line));
  const h = next(rows.filter((r) => r.kind === "handover" && r.uuid === c.uuid));
  const native = c.native;
  if (native === null) throw new TypeError("'NoneType' object is not subscriptable");
  require(h.claude_pid === native.pid &&
    h.claude_start ===
      `${native.boot}:${native.start}`, "handover did not name exact native PID/start");
  const starts = rows.filter(
    (r) =>
      r.kind === "capture_start" && get(r, "capture_id") === get(h, "capture_id") && r.seq < h.seq
  );
  if (c.capture) require(starts, "handover lacks positive capture-start witness");
  else {
    require(!truthy(
      h.capture_id
    ), `a handover with the capture off names capture ${repr(get(h, "capture_id"))}`);
  }
  const responses = modelAnswers(rows, h.seq);
  const auxiliary = rows.filter(
    (r) => r.kind === "response" && truthy(r.auxiliary) && r.seq > h.seq
  );
  require(truthy(responses) === response, "producer-response coverage precondition not met");
  const evidence = rows.filter(
    (r) => EVIDENCE.includes(r.kind) && namesTarget(c, r) && !(truthy(take) && r.kind === "take")
  );
  require(evidence.length ===
    0, `durable journal already holds evidence of the target: ${dumps(evidence)}`);
  const takes = rows.filter((r) => r.kind === "take" && r.uuid === c.uuid);
  if (take) {
    require(takes.length === 1 &&
      takes[0]?.seq > h.seq &&
      takes[0]?.evidence ===
        take, `durable journal does not hold exactly one take of the target from its ${take}: ${dumps(takes)}`);
  }
  const first = starts[0];
  c.event("coverage_preconditions", {
    handover_seq: h.seq,
    capture_id: get(h, "capture_id"),
    capture_start_seq: first ? first.seq : starts,
    response_seqs: responses.map((r) => r.seq),
    tool_use: responses.some((r) => truthy(r.tool_use)),
  });
  const line = Buffer.from(h.line, "base64");
  c.fact({
    handover: {
      seq: h.seq,
      claude_pid: h.claude_pid,
      claude_start: h.claude_start,
      capture_id: get(h, "capture_id"),
      line_sha256: sha(line),
      line_bytes: line.length,
    },
    capture_start: first
      ? {
          seq: first.seq,
          claude_version: get(first, "claude_version"),
          reason: get(first, "reason"),
        }
      : starts,
    responses_after_handover: responses.length,
    auxiliary_after_handover: auxiliary.length,
    response_tool_use_after_handover: responses.some((r) => truthy(r.tool_use)),
    durable_takes: takes,
  });
  return h;
}

export async function refuted(
  c: Pick<Case, "result" | "event">,
  control: string | null,
  rule: string,
  claim: string,
  oracle: () => unknown,
  observe: () => Rec | Promise<Rec> = () => ({})
): Promise<Rec> {
  try {
    await oracle();
  } catch (error) {
    if (!(error instanceof AssertionError)) throw error;
    const row = {
      control,
      broken_rule: rule,
      claimed_outcome: claim,
      oracle_failure: error.message,
      ...(await observe()),
    };
    c.result.controls.push(row);
    c.event("negative_control_killed", row);
    return row;
  }
  throw new AssertionError({ message: `control ${control} left the claimed outcome standing` });
}
