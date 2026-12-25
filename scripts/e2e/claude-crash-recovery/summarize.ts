#!/usr/bin/env bun
import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";

type Json = null | boolean | number | string | Json[] | { [key: string]: Json };
type Dict = { [key: string]: Json };

const SPACE =
  "[\\t-\\r\\x1c-\\x20\\x85\\xa0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000]";
const STRIP = new RegExp(`^${SPACE}+|${SPACE}+$`, "g");
// biome-ignore lint/suspicious/noControlCharactersInRegex: \x1c-\x1e end a line too.
const LINE_BREAK = /\r\n|[\n\v\f\r\x1c-\x1e\x85\u2028\u2029]/;

function print(...words: string[]): void {
  console.log(words.join(" "));
}

function isDict(value: Json): value is Dict {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function dict(value: Json): Dict {
  if (!isDict(value)) throw new TypeError(`${repr(value)} is not an object`);
  return value;
}

function get(value: Json, key: string, fallback: Json = null): Json {
  const object = dict(value);
  return Object.hasOwn(object, key) ? object[key] : fallback;
}

function item(value: Json, key: string): Json {
  const object = dict(value);
  if (!Object.hasOwn(object, key)) throw new Error(`KeyError: ${repr(key)}`);
  return object[key];
}

function list(value: Json): Json[] {
  if (Array.isArray(value)) return value;
  if (typeof value === "string") return Array.from(value);
  if (isDict(value)) return Object.keys(value);
  throw new TypeError(`${repr(value)} is not iterable`);
}

function text(value: Json): string {
  if (typeof value !== "string") throw new TypeError(`${repr(value)} is not a string`);
  return value;
}

function truthy(value: Json): boolean {
  if (Array.isArray(value)) return value.length > 0;
  if (isDict(value)) return Object.keys(value).length > 0;
  return Boolean(value);
}

function or(a: Json, b: Json): Json {
  return truthy(a) ? a : b;
}

function reprText(value: string): string {
  const quote = value.includes("'") && !value.includes('"') ? '"' : "'";
  let out = quote;
  for (const ch of value) {
    if (ch === quote || ch === "\\") out += `\\${ch}`;
    else if (ch === "\t") out += "\\t";
    else if (ch === "\n") out += "\\n";
    else if (ch === "\r") out += "\\r";
    else if (ch === " " || !/[\p{C}\p{Z}]/u.test(ch)) out += ch;
    else {
      const code = ch.codePointAt(0) ?? 0;
      const [prefix, width] =
        code <= 0xff
          ? (["x", 2] as const)
          : code <= 0xffff
            ? (["u", 4] as const)
            : (["U", 8] as const);
      out += `\\${prefix}${code.toString(16).padStart(width, "0")}`;
    }
  }
  return out + quote;
}

function repr(value: Json): string {
  if (typeof value === "string") return reprText(value);
  if (Array.isArray(value)) return `[${value.map(repr).join(", ")}]`;
  if (isDict(value)) {
    return `{${Object.entries(value)
      .map(([key, entry]) => `${reprText(key)}: ${repr(entry)}`)
      .join(", ")}}`;
  }
  return str(value);
}

function str(value: Json): string {
  if (value === null) return "None";
  if (value === true) return "True";
  if (value === false) return "False";
  if (typeof value === "string") return value;
  if (typeof value === "number") return String(value);
  return repr(value);
}

function quote(value: string): string {
  return JSON.stringify(value).replace(
    /[^\x20-\x7e]/g,
    (ch) => `\\u${ch.charCodeAt(0).toString(16).padStart(4, "0")}`
  );
}

function dumps(value: Json): string {
  if (typeof value === "string") return quote(value);
  if (Array.isArray(value)) return `[${value.map(dumps).join(", ")}]`;
  if (isDict(value)) {
    return `{${Object.keys(value)
      .sort()
      .map((key) => `${quote(key)}: ${dumps(value[key])}`)
      .join(", ")}}`;
  }
  return JSON.stringify(value);
}

function short(value: Json, limit = 400): string {
  const out = dumps(value);
  return out.length <= limit ? out : `${out.slice(0, limit)}...`;
}

function lastLine(value: Json): string {
  const stripped = text(value).replace(STRIP, "");
  if (stripped === "") throw new RangeError("the error holds only whitespace");
  const lines = stripped.split(LINE_BREAK);
  return lines[lines.length - 1];
}

function load(path: string): Json {
  return JSON.parse(readFileSync(path, "utf8"));
}

function names(dir: string): string[] {
  try {
    return readdirSync(dir);
  } catch {
    return [];
  }
}

function rowResults(pin: string): Json[] {
  return names(pin)
    .filter(
      (row) =>
        statSync(join(pin, row), { throwIfNoEntry: false })?.isDirectory() &&
        existsSync(join(pin, row, "result.json"))
    )
    .sort()
    .map((row) => load(join(pin, row, "result.json")));
}

function generation(g: Json): void {
  print(
    "  gen",
    str(item(g, "generation")),
    str(get(g, "mode")),
    str(get(g, "binary")),
    "bridge",
    str(get(or(get(g, "bridge"), {}), "pid")),
    "native",
    str(get(or(get(g, "native"), {}), "pid")),
    str(get(or(get(g, "native"), {}), "start")),
    "capture",
    str(get(g, "capture_id")),
    "gone",
    str(get(g, "native_gone_before_next"))
  );
  for (const line of list(get(g, "restart_log", []))) {
    print("    restart:", Array.from(text(line)).slice(-220).join(""));
  }
  if (truthy(get(g, "journal_restore"))) {
    print("    journal at the kill", short(item(g, "journal_restore")));
  }
  const restore = or(get(g, "launcher_restore"), {});
  print(
    "    launcher restore",
    short({
      resumed: get(restore, "resumed"),
      files: list(or(get(restore, "files"), [])).map((f) => item(f, "path")),
      after_restore: get(restore, "after_restore"),
    })
  );
  const envoy = or(get(g, "envoy"), {});
  print(
    "    claude-envoy",
    short({
      server: get(or(get(envoy, "server"), {}), "pid"),
      why: get(envoy, "why"),
      listener_sessions: get(envoy, "listener_sessions"),
    })
  );
}

function row(r: Json): void {
  print(`### ${str(item(r, "name"))}: ${str(item(r, "outcome"))}`);
  if (truthy(get(r, "error"))) print("error", lastLine(item(r, "error")));
  print(
    "  bridge",
    str(get(r, "bridge")),
    "| seam",
    str(or(get(r, "seam"), "none")),
    "|",
    str(or(get(r, "why_no_release_path"), ""))
  );
  print(
    "  seams used",
    list(or(get(r, "seams"), []))
      .map(text)
      .join(", ") || "none"
  );
  if (truthy(get(r, "control_seam"))) {
    print(
      "  control seam",
      str(item(r, "control_seam")),
      "|",
      str(or(get(r, "control_why_no_release_path"), ""))
    );
  }
  for (const g of list(get(r, "generations", []))) generation(g);
  for (const [key, value] of Object.entries(dict(get(r, "facts", {})))) {
    print("  fact", key, short(value));
  }
  for (const control of list(get(r, "controls", []))) print("  control", short(control, 900));
}

function main(root: string): void {
  for (const name of names(root)
    .filter((entry) => entry.startsWith("native-"))
    .sort()) {
    const pin = join(root, name);
    print(`## ${name}`);
    const inputs = load(join(pin, "inputs.json"));
    const keys = [
      "head",
      "version",
      "native_sha256",
      "bridge_sha256",
      "legion_sha256",
      "keeper_sha256",
      "envoy_channel_sha256",
      "controls",
    ];
    print("inputs", short(Object.fromEntries(keys.map((key) => [key, get(inputs, key)])), 1600));
    const summary = join(pin, "summary.json");
    for (const r of list(existsSync(summary) ? load(summary) : rowResults(pin))) row(r);
  }
}

if (process.argv.length !== 3) {
  console.error("usage: summarize.ts <evidence directory>");
  process.exit(1);
}
main(process.argv[2]);
