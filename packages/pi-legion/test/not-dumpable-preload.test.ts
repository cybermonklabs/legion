import { afterEach, expect, test } from "bun:test";
import { mkdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import {
  type Block,
  bunOptionsPath,
  type Cleanup,
  call,
  messageStream,
  ompRoot,
  type Request,
  serveStandin,
  spawnRpc,
  toolResultsIn,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import type { NotDumpableReport, ProcessReading } from "./not-dumpable-report";

// preload/not-dumpable.ts, which `legion worker-shim` names in a microVM pod's agent's BUN_OPTIONS
// beside its own pid in LEGION_NOT_DUMPABLE_PARENT: the agent, and only the agent, turns not
// dumpable before its own code runs, and every process that loads the module drops the module's
// `--preload` word and the variable from process.env and from the C environment. Each row starts a
// Bun process as the agent, with the test's pid named as the agent's parent, and reads what it and
// its own Bun child, started with no `env` as Oh My Pi's spawns start one, read of themselves
// (test/not-dumpable-report.ts); the controls run copies of the module with one line taken out.
// The module runs only in those processes, through their `--preload`, never in this one: an import
// would run it here. Its calls are Linux's (prctl, /proc), so every row skips elsewhere.
// The Oh My Pi row runs the pinned binary: LEGION_TEST_OMP names it, which ci.yaml's test-x86_64
// leg sets (.github/actions/install-omp). It needs no NATS server, so a run without the binary
// skips, except on GitHub Actions, where it fails, as this package's other real-binary rows do.

const PACKAGE_ROOT = path.resolve(import.meta.dir, "..");
const MODULE = path.join(PACKAGE_ROOT, "preload", "not-dumpable.ts");
const REPORT = path.join(import.meta.dir, "not-dumpable-report.ts");
const MARKER = path.join(import.meta.dir, "not-dumpable-marker.ts");
/** The variable the module reads, by the name `legion worker-shim` sets (the module's
 *  NOT_DUMPABLE_PARENT, shimwire's NotDumpableParentVariable): written here, since importing the
 *  module to read it would run the module in this process. */
const NOT_DUMPABLE_PARENT = "LEGION_NOT_DUMPABLE_PARENT";
/** A shell command that prints BUN_OPTIONS and LEGION_NOT_DUMPABLE_PARENT as they were handed to
 *  it, `unset` for one that was not: what the report's children and Oh My Pi's bash call run. */
const PRINT_NAMES =
  'printf "[%s] [%s]" "$(printenv BUN_OPTIONS || echo unset)" "$(printenv LEGION_NOT_DUMPABLE_PARENT || echo unset)"';

const notLinux = process.platform !== "linux";
const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";

const work = temporaryDirectory("not-dumpable-preload");
const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, 300_000);

interface Run {
  readonly exit: number;
  readonly stderr: string;
  readonly report?: NotDumpableReport;
}

/** Runs test/not-dumpable-report.ts as the agent: under `bunOptions`, with this process, its
 *  parent, as the pid the module is told is the agent's parent, in an environment of the row's
 *  own (HOME in the row's directory). */
async function runAgent(bunOptions: string): Promise<Run> {
  const home = path.join(work, "home");
  mkdirSync(home, { recursive: true });
  const child = Bun.spawn([process.execPath, REPORT, PRINT_NAMES], {
    cwd: work,
    env: {
      ...bunCacheOff,
      PATH: "/usr/local/bin:/usr/bin:/bin",
      HOME: home,
      BUN_OPTIONS: bunOptions,
      [NOT_DUMPABLE_PARENT]: String(process.pid),
    },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, exit] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return {
    exit,
    stderr,
    report: exit === 0 ? (JSON.parse(stdout) as NotDumpableReport) : undefined,
  };
}

/** The report of a run that must have exited 0; a run that did not fails, naming its stderr. */
function reportOf(run: Run): NotDumpableReport {
  expect({ exit: run.exit, stderr: run.exit === 0 ? "" : run.stderr }).toEqual({
    exit: 0,
    stderr: "",
  });
  return run.report as NotDumpableReport;
}

/** A copy of the module in the row's directory with `from`, which it holds exactly once, put as
 *  `to`: the negative controls' module. */
function moduleCopy(name: string, from: string, to: string): string {
  const source = readFileSync(MODULE, "utf8");
  expect(source.split(from).length - 1).toBe(1);
  const copy = path.join(work, name);
  writeFileSync(copy, source.replace(from, to));
  return bunOptionsPath(copy);
}

/** The owners of a process that is not dumpable: root owns its /proc/<pid>/status, or the overflow
 *  uid where the user namespace maps no root (65534 in a Legion pod), and its /proc/<pid> stays its
 *  own. A process of uid 0 has both owned by root, so there the two are not compared, and the line
 *  logged says so. */
function expectNotDumpableOwners(
  who: string,
  reading: Pick<ProcessReading, "pid" | "uid" | "statusOwner" | "procOwner">
): void {
  console.log(
    `${who}: uid ${reading.uid}, /proc/${reading.pid}/status owned by ${reading.statusOwner}, /proc/${reading.pid} by ${reading.procOwner}` +
      (reading.uid === 0 ? "; uid 0, so the two owners are not compared" : "")
  );
  expect(reading.procOwner).toBe(reading.uid);
  if (reading.uid !== 0) expect(reading.statusOwner).not.toBe(reading.procOwner);
}

/** Both names gone, as a child the process starts prints them. */
const NEITHER = "[unset] [unset]";

test.skipIf(notLinux)(
  "the agent: a Bun process whose parent is the pid LEGION_NOT_DUMPABLE_PARENT names is not dumpable, and drops the module's word and the variable, keeping --smol",
  async () => {
    const options = `--smol --preload=${bunOptionsPath(MODULE)}`;
    const report = reportOf(await runAgent(options));
    expect(report.ppid).toBe(process.pid);
    expectNotDumpableOwners("agent", report);
    const kept = { BUN_OPTIONS: "--smol", LEGION_NOT_DUMPABLE_PARENT: null };
    expect({
      dumpable: report.dumpable,
      processEnv: report.processEnv,
      cEnv: report.cEnv,
      nodeChildProcess: report.children.nodeChildProcess,
      bunSpawnProcessEnv: report.children.bunSpawnProcessEnv,
    }).toEqual({
      dumpable: 0,
      processEnv: kept,
      cEnv: kept,
      nodeChildProcess: { status: 0, out: "[--smol] [unset]" },
      bunSpawnProcessEnv: { status: 0, out: "[--smol] [unset]" },
    });
  }
);

// The pod's own BUN_OPTIONS, which the shim's word follows (shimwire.PreloadedAgentEnv), goes on to
// every command as the pod wrote it: Bun reads a quoted value as one word with its spaces, so the
// module takes out its own word alone and leaves the rest of the text untouched.
test.skipIf(notLinux)(
  "the agent keeps the rest of BUN_OPTIONS as the pod wrote it, a quoted value's run of spaces included",
  async () => {
    const other = "--smol --title='legion  agent'";
    const report = reportOf(await runAgent(`${other} --preload=${bunOptionsPath(MODULE)}`));
    expect(report.dumpable).toBe(0);
    const kept = { BUN_OPTIONS: other, LEGION_NOT_DUMPABLE_PARENT: null };
    expect({ processEnv: report.processEnv, cEnv: report.cEnv }).toEqual({
      processEnv: kept,
      cEnv: kept,
    });
  }
);

test.skipIf(notLinux)(
  "control: the agent's module with its prctl call taken out refuses to start, naming the 1 it read",
  async () => {
    const copy = moduleCopy(
      "without-prctl.ts",
      "    libc.symbols.prctl(PR_SET_DUMPABLE, 0, 0, 0, 0);\n",
      ""
    );
    const run = await runAgent(`--smol --preload=${copy}`);
    expect(run.exit).not.toBe(0);
    expect(run.stderr).toContain("prctl(PR_GET_DUMPABLE) read 1 after prctl(PR_SET_DUMPABLE, 0)");
  }
);

test.skipIf(notLinux)(
  "not the agent: the agent's Bun child, started with no env, runs the module from Bun's startup environment, stays dumpable, and drops the module's word and the variable",
  async () => {
    const options = `--smol --preload=${bunOptionsPath(MODULE)}`;
    const { pid, grandchild } = reportOf(await runAgent(options));
    console.log(
      `not the agent: uid ${grandchild.uid}, /proc/${grandchild.pid}/status owned by ${grandchild.statusOwner}, /proc/${grandchild.pid} by ${grandchild.procOwner}`
    );
    const kept = { BUN_OPTIONS: "--smol", LEGION_NOT_DUMPABLE_PARENT: null };
    expect({
      ppid: grandchild.ppid,
      handed: grandchild.handed,
      dumpable: grandchild.dumpable,
      statusOwner: grandchild.statusOwner,
      procOwner: grandchild.procOwner,
      processEnv: grandchild.processEnv,
      cEnv: grandchild.cEnv,
    }).toEqual({
      // Its parent is the agent, not the pid the variable it was handed names.
      ppid: pid,
      handed: { BUN_OPTIONS: options, LEGION_NOT_DUMPABLE_PARENT: String(process.pid) },
      dumpable: 1,
      statusOwner: grandchild.uid,
      procOwner: grandchild.uid,
      processEnv: kept,
      cEnv: kept,
    });
  }
);

test.skipIf(notLinux)(
  "control: the module with its parent check taken out makes the agent's Bun child, started the same way, not dumpable",
  async () => {
    const copy = moduleCopy("without-parent-check.ts", "if (parent === process.ppid) {", "{");
    const { grandchild } = reportOf(await runAgent(`--smol --preload=${copy}`));
    // Its dumpable 0 is the copy's doing, so it is also the proof that it ran the copy: as a
    // process that is not dumpable it may not open its own /proc/self/environ to show it was
    // handed the copy's word.
    expect(grandchild.dumpable).toBe(0);
    expectNotDumpableOwners("the agent's Bun child, without the parent check", grandchild);
  }
);

test.skipIf(notLinux)(
  "a Bun process that is not dumpable reads its own status, fd and maps, and starts and waits for a child",
  async () => {
    // The two-word form, which the module drops as it drops `--preload=<path>`.
    const report = reportOf(await runAgent(`--preload ${bunOptionsPath(MODULE)}`));
    console.log(
      `not dumpable: /proc/self/status ${report.own.statusLines} lines, /proc/self/fd ${report.own.fds} entries, /proc/self/maps ${report.own.mapsLines} lines`
    );
    expect(report.dumpable).toBe(0);
    expect(report.processEnv.BUN_OPTIONS).toBeNull();
    expect(report.own.statusLines).toBeGreaterThan(1);
    expect(report.own.fds).toBeGreaterThan(0);
    expect(report.own.mapsLines).toBeGreaterThan(1);
    expect({
      waited: report.children.waited,
      nodeChildProcess: report.children.nodeChildProcess,
    }).toEqual({ waited: 0, nodeChildProcess: { status: 0, out: NEITHER } });
  }
);

/** One line of the marker preload (test/not-dumpable-marker.ts). */
interface Marker {
  readonly pid: number;
  readonly execPath: string;
  readonly dumpable: number;
  readonly statusOwner: number;
  readonly procOwner: number;
}

/** The record the process `pid` wrote, parsing `text`'s lines only up to it; undefined where it
 *  wrote none. */
function markerOf(text: string, pid: number): Marker | undefined {
  for (const line of text.split("\n")) {
    if (line === "") continue;
    const marker = JSON.parse(line) as Marker;
    if (marker.pid === pid) return marker;
  }
  return undefined;
}

test.skipIf(notLinux || (omp === undefined && !onActions))(
  "the pinned Oh My Pi is not dumpable before its own code runs, and a command its bash tool starts finds neither the module's word nor the variable",
  async () => {
    if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const { root, home, workspace, sessions } = await ompRoot(omp, "not-dumpable-omp-", cleanup);
    const prompt = "NOT-DUMPABLE-ROW: print BUN_OPTIONS and LEGION_NOT_DUMPABLE_PARENT.";
    // The stand-in model: the turn the prompt starts calls the bash tool once, the turn its result
    // starts ends; any other request gets one word.
    const { requests, base } = serveStandin(cleanup, (url, body) => {
      if (url.pathname === "/anthropic/v1/messages") {
        const request: Request = { path: url.pathname, body };
        const blocks: Block[] =
          toolResultsIn(request).length > 0
            ? [{ type: "text", text: "Done." }]
            : JSON.stringify(body.messages ?? null).includes(prompt)
              ? [call("bash", { command: PRINT_NAMES })]
              : [{ type: "text", text: "OK" }];
        return new Response(messageStream(blocks, `msg_${requests.length}`), {
          headers: { "content-type": "text/event-stream" },
        });
      }
      if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
      return new Response("not served", { status: 404 });
    });
    await writeStandinProfile(home, base);

    // The marker preload runs after the module and before Oh My Pi's code, and writes its line
    // before Oh My Pi prints anything: the marker file read once, at omp's first RPC frame, holds
    // omp's record, which says what omp was once the module had run.
    const marker = path.join(root, "marker.jsonl");
    let atFirstFrame: string | undefined;
    const rpc = spawnRpc(
      omp,
      {
        extensions: [],
        home,
        workspace,
        sessions,
        env: {
          BUN_OPTIONS: `--preload=${bunOptionsPath(MODULE)} --preload=${bunOptionsPath(MARKER)}`,
          // The test starts omp itself, so the test is the agent's parent here, as the shim is in
          // a pod.
          [NOT_DUMPABLE_PARENT]: String(process.pid),
          NOT_DUMPABLE_MARKER_FILE: marker,
        },
        onFrame: () => {
          if (atFirstFrame !== undefined) return;
          try {
            atFirstFrame = readFileSync(marker, "utf8");
          } catch (error) {
            // No file yet is a marker that came after omp's first output. Any other failure is the
            // read's own: thrown here, it ends the harness's read of omp's stream, whose `closed`
            // then fails the row with it.
            if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
            atFirstFrame = "";
          }
        },
      },
      cleanup
    );
    rpc.send({ type: "prompt", message: prompt });

    const answered = await Promise.race([
      until("the turn that carries the bash call's result", () =>
        requests.find((request) => toolResultsIn(request).length > 0)
      ),
      rpc.closed,
    ]);
    // omp is still running: its status file's owner against its directory's, read from here.
    const owners = {
      pid: rpc.pid,
      uid: process.getuid?.() ?? -1,
      statusOwner: statSync(`/proc/${rpc.pid}/status`).uid,
      procOwner: statSync(`/proc/${rpc.pid}`).uid,
    };
    const result = toolResultsIn(answered)[0];
    const first = markerOf(atFirstFrame ?? "", rpc.pid);
    console.log(
      `omp ${rpc.pid}: its marker at its first frame ${JSON.stringify(first)}; the bash call's result ${JSON.stringify(result)}`
    );
    await rpc.end();

    expectNotDumpableOwners("omp", owners);
    expect(first).toMatchObject({ dumpable: 0 });
    // The marker's own word stays: the module drops its word alone.
    expect(result).toMatchObject({ is_error: false });
    expect(result?.text).toContain(`[--preload=${MARKER}] [unset]`);
    expect(result?.text).not.toContain(MODULE);
  }
);
