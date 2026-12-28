import { afterEach, expect, setDefaultTimeout, test } from "bun:test";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readFileSync,
  rmSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import type { Subprocess } from "bun";
import { fileLimit } from "../src/row-clock";
import { temporaryDirectories } from "../src/temporary-directories";

const mode = process.env["CLEANUP_CONTROL"];
if (mode === "stop") setDefaultTimeout(fileLimit(6_500));
const make = temporaryDirectories("cleanup-row");
let first: string;
let extra: string;
let second: string;
let third: string;
const removers: Subprocess[] = [];
const spawn = Bun.spawn;
Bun.spawn = ((...args: unknown[]) => {
  const child = Reflect.apply(spawn, Bun, args) as Subprocess;
  const argv = args[0];
  if (Array.isArray(argv) && typeof argv[1] === "string" && argv[1].endsWith("/remove-trees.ts")) {
    removers.push(child);
    if (mode === "omit" && removers.length === 1) {
      const send = child.send.bind(child);
      child.send = () => {
        child.send = send;
        send([]);
      };
    }
  }
  return child;
}) as typeof spawn;

if (mode === "recreate") {
  afterEach(() => {
    if (first && !existsSync(first)) {
      mkdirSync(first);
      writeFileSync(join(first, "late-state"), "late");
    }
  });
}

test("leaves two trees, with a read-only directory and an outside directory link", () => {
  first = make();
  extra = make("extra");
  writeFileSync(join(extra, "state"), "first row");
  const outside = process.env["CLEANUP_OUTSIDE"];
  expect(outside).toBeDefined();
  if (!outside) throw new Error("CLEANUP_OUTSIDE is required");
  const nested = join(first, "nested");
  mkdirSync(nested);
  writeFileSync(join(nested, "state"), "first row");
  chmodSync(nested, 0o500);
  symlinkSync(outside, join(first, "outside"));
});

test("sees a freshly allocated directory after the first removal", () => {
  second = make();
  expect(second).not.toBe(first);
  expect(existsSync(join(second, "nested"))).toBe(false);
  expect(existsSync(extra)).toBe(mode === "omit");
  expect(existsSync(first)).toBe(mode === "recreate");
  if (mode === "stop" || mode === "die") {
    const [remover] = removers;
    if (!remover) throw new Error("the first row started no removal process");
    expect(remover.exitCode).toBeNull();
    remover.kill("SIGSTOP");
    if (mode === "die") {
      const send = remover.send.bind(remover);
      remover.send = (request) => {
        send(request);
        remover.kill("SIGKILL");
      };
    }
  }
});

test("waits for requests and reaps a stopped remover", () => {
  try {
    expect(removers).toHaveLength(1);
    expect(existsSync(second)).toBe(mode === "stop" || mode === "die");
    if (mode === "stop" || mode === "die") {
      const [remover] = removers;
      if (!remover) throw new Error("the stopped removal process was not observed");
      expect(remover.signalCode).toBe("SIGKILL");
      expect(() => process.kill(remover.pid, 0)).toThrow(
        expect.objectContaining({ code: "ESRCH" })
      );
      third = make("replacement");
      writeFileSync(join(third, "state"), "third row");
    }
    const outside = process.env["CLEANUP_OUTSIDE"];
    if (!outside) throw new Error("CLEANUP_OUTSIDE is required");
    expect(readFileSync(join(outside, "keep"), "utf8")).toBe("keep");
    expect(statSync(outside).mode & 0o777).toBe(0o500);
  } finally {
    if ((mode === "stop" || mode === "die") && second) rmSync(second, { recursive: true, force: true });
  }
});

if (mode === "stop" || mode === "die") {
  test("the next worker removed the replacement row's tree", () => {
    expect(removers).toHaveLength(2);
    expect(removers[1]?.pid).not.toBe(removers[0]?.pid);
    expect(existsSync(third)).toBe(false);
  });
}
