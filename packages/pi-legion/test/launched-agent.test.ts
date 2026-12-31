import { expect, test } from "bun:test";
import { join, resolve } from "node:path";
import { bunOptionsPath } from "@legion/pi-shared/test/omp-harness";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

const production = resolve(import.meta.dir, "../preload/not-dumpable.ts");
const ownReport = "LEGION_LAUNCHED_AGENT";
const slotEndpoint = "LEGION_LAUNCH_REPORT_FD";
const legacyParent = "LEGION_NOT_DUMPABLE_PARENT";
const testRoot = temporaryDirectory("launch-preload");

const common = `
import { dlopen, FFIType, ptr } from 'bun:ffi';
import { readFileSync } from 'node:fs';
const libc = dlopen('libc.so.6', {
  prctl: { args: [FFIType.i32, FFIType.u64, FFIType.u64, FFIType.u64, FFIType.u64], returns: FFIType.i32 },
  setenv: { args: [FFIType.ptr, FFIType.ptr, FFIType.i32], returns: FFIType.i32 },
  getenv: { args: [FFIType.ptr], returns: FFIType.cstring },
});
const keys = ${JSON.stringify([ownReport, slotEndpoint, legacyParent])};
const [marker, fdName, parentName] = keys;
function localEnv(name) {
  return libc.symbols.getenv(ptr(Buffer.from(name + '\\0')))?.toString() || null;
}
function setEnv(name, value) {
  process.env[name] = value;
  if (libc.symbols.setenv(ptr(Buffer.from(name + '\\0')), ptr(Buffer.from(value + '\\0')), 1) !== 0) throw new Error('set fixture input');
}
function observe(stage) {
  const stat = readFileSync('/proc/self/stat', 'utf8');
  const proc = /^\\d+ \\(.*\\) ([^\\n]+)$/.exec(stat.trim());
  if (!proc) throw new Error('could not read the test subject stat');
  const contents = proc[1].split(' ');
  return {
    stage, pid: process.pid, parent: Number(contents[1]), tick: contents[19], dumpable: libc.symbols.prctl(3, 0, 0, 0, 0),
    marker: process.env[marker] ?? null, endpoint: process.env[fdName] ?? null,
    cMarker: localEnv(marker), cEndpoint: localEnv(fdName), cParent: localEnv(parentName),
  };
}
`;

interface Phase {
  readonly stage: "before" | "after";
  readonly pid: number;
  readonly parent: number;
  readonly tick: string;
  readonly dumpable: number;
  readonly marker: string | null;
  readonly endpoint: string | null;
  readonly cMarker: string | null;
  readonly cEndpoint: string | null;
  readonly cParent: string | null;
}

for (const row of [
  { name: "matching report", marker: "self", parent: "other", want: 0 },
  { name: "no marker and non-shim parent", marker: "none", parent: "other", want: 1 },
  { name: "legacy direct-shim parent", marker: "none", parent: "real", want: 0 },
  { name: "right PID and wrong tick", marker: "wrong-tick", parent: "other", want: 1 },
  { name: "right tick and wrong live PID", marker: "wrong-pid", parent: "other", want: 1 },
  { name: "malformed marker", marker: "malformed", parent: "other", want: 1 },
]) {
  test.skipIf(process.platform !== "linux")(`launch report preload: ${row.name}`, async () => {
    const first = join(testRoot, `${row.marker}-${row.parent}-before.ts`);
    const command = join(testRoot, `${row.marker}-${row.parent}-agent.ts`);
    await Bun.write(first, `${common}
const subject = observe('before');
const choice = ${JSON.stringify(row.marker)};
const otherPid = subject.parent;
if (choice === 'self') setEnv(marker, subject.pid + ':' + subject.tick);
else if (choice === 'wrong-tick') setEnv(marker, subject.pid + ':' + (BigInt(subject.tick) + 1n));
else if (choice === 'wrong-pid') setEnv(marker, otherPid + ':' + subject.tick);
else if (choice === 'malformed') setEnv(marker, subject.pid + ':bogus');
setEnv(fdName, '59');
setEnv(parentName, ${JSON.stringify(row.parent)} === 'real' ? String(otherPid) : String(subject.pid));
console.log(JSON.stringify(observe('before')));
libc.close();
`);
    await Bun.write(command, `${common}\nconsole.log(JSON.stringify(observe('after')));\nlibc.close();\n`);
    const child = Bun.spawn([process.execPath, command], {
      cwd: testRoot,
      env: {
        ...bunCacheOff,
        BUN_OPTIONS: `--preload=${bunOptionsPath(first)} --preload=${bunOptionsPath(production)}`,
      },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [stdout, stderr, exit] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    expect({ exit, stderr }).toEqual({ exit: 0, stderr: "" });
    const observed = stdout.trim().split("\n").map((line): Phase => JSON.parse(line));
    expect(observed.map((phase) => phase.stage)).toEqual(["before", "after"]);
    const [before, after] = observed;
    expect(before).toMatchObject({ pid: child.pid, parent: process.pid, dumpable: 1, endpoint: "59", cEndpoint: "59" });
    expect(before.cMarker).toBe(before.marker);
    expect(before.marker === null).toBe(row.marker === "none");
    expect(after).toEqual({
      stage: "after", pid: before.pid, parent: before.parent, tick: before.tick, dumpable: row.want,
      marker: null, endpoint: null, cMarker: null, cEndpoint: null, cParent: null,
    });
  });
}
