import { afterEach, expect } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { ownGroup, untilRunning } from "./own-group";
import { procRootOf } from "./proc-root";
import { libRowBoundMs, rowWaits } from "./row-waits";
import { shellQuote } from "./script-functions";

const leftovers = join(import.meta.dir, "leftovers.sh");
const dir = temporaryDirectory("leftovers-test");
const host = hostGate({ programs: ["perl", "sleep", "find"] });
const prefix = "legion-e2e-leftovers-test";
const waits = rowWaits(libRowBoundMs);

const started: number[] = [];
afterEach(() => {
  for (const pid of started.splice(0)) {
    try {
      process.kill(pid, "SIGKILL");
    } catch {}
  }
});
async function sleeper(
  options: { cwd?: string; env?: Record<string, string>; argv?: string[] } = {}
) {
  const child = Bun.spawn(ownGroup(options.argv ?? ["sleep", "60"]), {
    cwd: options.cwd ?? dir,
    env: { PATH: process.env.PATH ?? "", ...(options.env ?? {}) },
    stdout: "ignore",
    stderr: "ignore",
  });
  started.push(child.pid);
  await untilRunning(child.pid, options.argv?.[0] ?? "sleep", waits.end());
  return child.pid;
}
function goneDriver(): number {
  const gone = Bun.spawnSync(["true"]);
  return gone.pid;
}
let noContainers = "";
function dockerListingNone(): string {
  if (noContainers === "") {
    noContainers = mkdtempSync(join(dir, "docker-"));
    writeFileSync(join(noContainers, "docker"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  }
  return noContainers;
}
function check(root: string, bin = "", inExitTrap = false) {
  const call = `refuse_leftovers ${prefix}; echo "status $?"`;
  const ran = Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -u\nfail() { printf '%s\\n' "$*"; return 1; }\n. ${JSON.stringify(leftovers)}\n${inExitTrap ? `trap '${call}' EXIT\nexit 0` : call}`,
    ],
    {
      env: {
        PATH: `${bin}${bin ? ":" : ""}${dockerListingNone()}:${process.env.PATH ?? ""}`,
        proc_root: root,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  return { out: ran.stdout.toString(), err: ran.stderr.toString() };
}

host.test(
  "names each process an earlier run left, by its command line, its environment or its working directory, and no process of a live run",
  async () => {
    const gone = goneDriver();
    const runDir = mkdtempSync(`/tmp/${prefix}.${gone}.`);
    const liveDir = mkdtempSync(`/tmp/${prefix}.${process.pid}.`);
    try {
      const byArgs = await sleeper({ argv: ["bash", "-c", "sleep 60; :", "bash", runDir] });
      const byEnv = await sleeper({ env: { RUN: `${runDir}/state` } });
      const byCwd = await sleeper({ cwd: runDir });
      const live = await sleeper({ cwd: liveDir });
      const none = await sleeper();
      const r = check(procRootOf(dir, [byArgs, byEnv, byCwd, live, none]));
      expect(r.err).toBe("");
      const said = r.out;
      for (const pid of [byArgs, byEnv, byCwd]) expect(said).toContain(`process ${pid}, `);
      for (const pid of [live, none]) expect(said).not.toContain(`process ${pid}, `);
      expect(said).toEndWith("status 1\n");
    } finally {
      for (const pid of started.splice(0)) {
        try {
          process.kill(pid, "SIGKILL");
        } catch {}
      }
      Bun.spawnSync(["rm", "-rf", runDir, liveDir]);
    }
  }
);

host.test(
  "names a process of an earlier run whose work directory is under another TMPDIR than /tmp",
  async () => {
    const gone = goneDriver();
    const base = join(dir, "elsewhere");
    mkdirSync(base, { recursive: true });
    const runDir = mkdtempSync(join(base, `${prefix}.${gone}.`));
    try {
      const byCwd = await sleeper({ cwd: runDir });
      const byEnv = await sleeper({ env: { RUN: `${runDir}/state` } });
      const r = check(procRootOf(dir, [byCwd, byEnv]));
      expect(r.err).toBe("");
      for (const pid of [byCwd, byEnv]) expect(r.out).toContain(`process ${pid}, `);
      expect(r.out).toEndWith("status 1\n");
    } finally {
      for (const pid of started.splice(0)) {
        try {
          process.kill(pid, "SIGKILL");
        } catch {}
      }
      Bun.spawnSync(["rm", "-rf", runDir]);
    }
  }
);

host.test(
  "starts no program for each process it reads: the working directories it needs are read by one find",
  async () => {
    const bin = mkdtempSync(join(dir, "bin-"));
    const calls = join(bin, "calls");
    writeFileSync(calls, "");
    for (const tool of ["tr", "readlink", "cat"]) {
      writeFileSync(
        join(bin, tool),
        `#!/bin/sh\nprintf '%s\\n' ${tool} >>${shellQuote(calls)}\nexec /usr/bin/${tool} "$@"\n`,
        { mode: 0o755 }
      );
    }
    const pids: number[] = [];
    for (let i = 0; i < 20; i++) pids.push(await sleeper());
    const r = check(procRootOf(dir, pids), bin);
    expect(r.err).toBe("");
    expect(r.out).toBe("status 0\n");
    expect(readFileSync(calls, "utf8")).toBe("");
  }
);

host.test("a proc root that lists no process is reported, and found no leftover", () => {
  const empty = mkdtempSync(join(dir, "empty-"));
  mkdirSync(join(empty, "not-a-pid"));
  const r = check(empty);
  expect(r.err).toBe("");
  expect(r.out).toBe(
    `refuse_leftovers: ${empty} lists no process, so whether an earlier ${prefix} run left processes running was not read\nstatus 2\n`
  );
});

function findStub(body: string) {
  const bin = mkdtempSync(join(dir, "find-"));
  writeFileSync(join(bin, "find"), `#!/bin/sh\n${body}\n`, { mode: 0o755 });
  return bin;
}
host.test(
  "a find that fails, that a signal ends or that is too old for -files0-from is reported with 2, and one that meets only unreadable entries is not",
  async () => {
    const root = procRootOf(dir, [await sleeper()]);
    const said = (bin: string) => check(root, bin);
    const tooOld = said(findStub(`echo "find: unknown predicate \\\`-files0-from'" >&2\nexit 1`));
    expect(tooOld).toEqual({
      out: `refuse_leftovers: find exited 1 reading the working directories under ${root}: find: unknown predicate \`-files0-from'\nstatus 2\n`,
      err: "",
    });
    const killed = said(findStub("kill -KILL $$"));
    expect(killed).toEqual({
      out: `refuse_leftovers: find exited 137 reading the working directories under ${root}: find ended with status 137 and printed nothing\nstatus 2\n`,
      err: "",
    });
    const find = hostTool("find");
    if (find === null) throw new Error("find is not on PATH");
    const unreadable = said(
      findStub(
        `${shellQuote(find)} "$@"\necho "find: '$proc_root/1/cwd': Permission denied" >&2\nexit 1`
      )
    );
    expect(unreadable).toEqual({ out: "status 0\n", err: "" });
  }
);

host.test(
  "a find that a signal ends is reported with 2 from an EXIT trap after a passing run too",
  async () => {
    const root = procRootOf(dir, [await sleeper()]);
    expect(check(root, findStub("kill -KILL $$"), true)).toEqual({
      out: `refuse_leftovers: find exited 137 reading the working directories under ${root}: find ended with status 137 and printed nothing\nstatus 2\n`,
      err: "",
    });
  }
);
