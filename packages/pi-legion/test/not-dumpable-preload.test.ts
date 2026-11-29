import { afterEach, expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import {
  type Block,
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
import { NOT_DUMPABLE_PARENT } from "../preload/not-dumpable";
import type { NotDumpableReport } from "./not-dumpable-report";

// preload/not-dumpable.ts, which `legion worker-shim` names in a microVM pod's agent's BUN_OPTIONS
// beside its own pid in LEGION_NOT_DUMPABLE_PARENT: the agent, and only the agent, turns not
// dumpable before its own code runs, and every process that loads the module drops the module's
// `--preload` word and the variable from process.env and from the C environment. Each row starts a
// Bun process with an environment of its own and reads what that process reads of itself
// (test/not-dumpable-report.ts); the controls run copies of the module with one line taken out.
// The Oh My Pi row runs the pinned binary: LEGION_TEST_OMP names it, which CI's pi-legion job sets
// (.github/actions/install-omp). It needs no NATS server, so a run without the binary skips, except
// on GitHub Actions, where it fails, as this package's other real-binary rows do.

const PACKAGE_ROOT = path.resolve(import.meta.dir, "..");
const MODULE = path.join(PACKAGE_ROOT, "preload", "not-dumpable.ts");
const REPORT = path.join(import.meta.dir, "not-dumpable-report.ts");
const MARKER = path.join(import.meta.dir, "not-dumpable-marker.ts");
/** A shell command that prints BUN_OPTIONS and LEGION_NOT_DUMPABLE_PARENT as they were handed to
 *  it, `unset` for one that was not: what the report's children and Oh My Pi's bash call run. */
const PRINT_NAMES =
  'printf "[%s] [%s]" "$(printenv BUN_OPTIONS || echo unset)" "$(printenv LEGION_NOT_DUMPABLE_PARENT || echo unset)"';

const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";

const work = temporaryDirectory("not-dumpable-preload");
const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

/** BUN_OPTIONS splits on whitespace, so a path in it can hold none. */
function preloadable(file: string): string {
  if (/\s/.test(file)) throw new Error(`BUN_OPTIONS cannot carry the preload's path ${file}`);
  return file;
}

interface Run {
  readonly exit: number;
  readonly stderr: string;
  readonly report?: NotDumpableReport;
}

/** Runs test/not-dumpable-report.ts under `bunOptions`, with `parent` as the pid the module is told
 *  is the agent's parent, in an environment of the row's own: HOME in the row's directory. */
async function runReport(bunOptions: string, parent: number): Promise<Run> {
  const home = path.join(work, "home");
  mkdirSync(home, { recursive: true });
  const child = Bun.spawn([process.execPath, REPORT, PRINT_NAMES], {
    cwd: work,
    env: {
      ...bunCacheOff,
      PATH: "/usr/local/bin:/usr/bin:/bin",
      HOME: home,
      BUN_OPTIONS: bunOptions,
      [NOT_DUMPABLE_PARENT]: String(parent),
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
  return preloadable(copy);
}

/** Both names gone, as a child the process starts prints them. */
const NEITHER = "[unset] [unset]";

test("the agent: a Bun process whose parent is the pid LEGION_NOT_DUMPABLE_PARENT names is not dumpable, and drops the module's word and the variable, keeping --smol", async () => {
  const report = reportOf(await runReport(`--smol --preload=${preloadable(MODULE)}`, process.pid));
  console.log(
    `agent: uid ${report.uid}, /proc/self/status owned by ${report.statusOwner}, /proc/${report.pid} by ${report.procOwner}; ` +
      `a Bun.spawn with no env hands its child ${report.children.bunSpawnNoEnv.out}, Bun's startup copy of the environment`
  );
  expect(report.ppid).toBe(process.pid);
  // Root owns the status file of a process that is not dumpable, or the overflow uid where the
  // user namespace maps no root (65534 in a Legion pod); the directory stays the process's own.
  expect(report.procOwner).toBe(report.uid);
  expect(report.statusOwner).not.toBe(report.procOwner);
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
});

test("control: the agent's module with its prctl call taken out refuses to start, naming the 1 it read", async () => {
  const copy = moduleCopy("without-prctl.ts", "  libc.prctl(PR_SET_DUMPABLE, 0, 0, 0, 0);\n", "");
  const run = await runReport(`--smol --preload=${copy}`, process.pid);
  expect(run.exit).not.toBe(0);
  expect(run.stderr).toContain("prctl(PR_GET_DUMPABLE) read 1 after prctl(PR_SET_DUMPABLE, 0)");
});

test("not the agent: a Bun process whose parent is another pid stays dumpable, and still drops the module's word and the variable", async () => {
  // The test process's own parent: the child's grandparent, as the shim is to a Bun child of the
  // agent.
  expect(process.ppid).not.toBe(process.pid);
  const report = reportOf(await runReport(`--preload=${preloadable(MODULE)}`, process.ppid));
  console.log(
    `not the agent: uid ${report.uid}, /proc/self/status owned by ${report.statusOwner}, /proc/${report.pid} by ${report.procOwner}`
  );
  const gone = { BUN_OPTIONS: null, LEGION_NOT_DUMPABLE_PARENT: null };
  expect({
    dumpable: report.dumpable,
    statusOwner: report.statusOwner,
    procOwner: report.procOwner,
    processEnv: report.processEnv,
    cEnv: report.cEnv,
    nodeChildProcess: report.children.nodeChildProcess.out,
  }).toEqual({
    dumpable: 1,
    statusOwner: report.uid,
    procOwner: report.uid,
    processEnv: gone,
    cEnv: gone,
    nodeChildProcess: NEITHER,
  });
});

test("control: the module with its parent check taken out makes that same process not dumpable", async () => {
  const copy = moduleCopy("without-parent-check.ts", "if (parent === process.ppid) {", "{");
  const report = reportOf(await runReport(`--preload=${copy}`, process.ppid));
  expect(report.dumpable).toBe(0);
  expect(report.statusOwner).not.toBe(report.procOwner);
});

test("a Bun process that is not dumpable reads its own status, fd and maps, and starts and waits for a child", async () => {
  // The two-word form, which the module drops as it drops `--preload=<path>`.
  const report = reportOf(await runReport(`--preload ${preloadable(MODULE)}`, process.pid));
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
});

test("the packed package ships the module at preload/not-dumpable.ts, the path the worker image's shim names", () => {
  const manifest = JSON.parse(readFileSync(path.join(PACKAGE_ROOT, "package.json"), "utf8")) as {
    readonly files: readonly string[];
  };
  expect(manifest.files).toContain("preload");
  expect(existsSync(MODULE)).toBe(true);
});

/** The one line of the marker file the process `pid` wrote, or undefined where it wrote none. */
function markerOf(text: string, pid: number): Record<string, unknown> | undefined {
  return text
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line) as Record<string, unknown>)
    .find((line) => line.pid === pid);
}

test.skipIf(omp === undefined && !onActions)(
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
    // before Oh My Pi prints anything: the marker file as it was when omp's first RPC frame came is
    // the proof of that order.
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
          BUN_OPTIONS: `--preload=${preloadable(MODULE)} --preload=${preloadable(MARKER)}`,
          // The test starts omp itself, so the test is the agent's parent here, as the shim is in
          // a pod.
          [NOT_DUMPABLE_PARENT]: String(process.pid),
          NOT_DUMPABLE_MARKER_FILE: marker,
        },
        onFrame: () => {
          atFirstFrame ??= existsSync(marker) ? readFileSync(marker, "utf8") : "";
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
    // omp is still running: its status file's owner against its directory's.
    const owners = {
      status: statSync(`/proc/${rpc.pid}/status`).uid,
      proc: statSync(`/proc/${rpc.pid}`).uid,
    };
    const result = toolResultsIn(answered)[0];
    const markers = readFileSync(marker, "utf8");
    console.log(
      `omp ${rpc.pid}: /proc/${rpc.pid}/status owned by ${owners.status}, /proc/${rpc.pid} by ${owners.proc}; ` +
        `marker ${JSON.stringify(markerOf(markers, rpc.pid))}; the bash call's result ${JSON.stringify(result)}`
    );
    await rpc.end();

    expect(owners.status).not.toBe(owners.proc);
    expect(markerOf(markers, rpc.pid)).toMatchObject({ dumpable: 0 });
    expect(markerOf(atFirstFrame ?? "", rpc.pid)).toBeDefined();
    // The marker's own word stays: the module drops its word alone.
    expect(result).toMatchObject({ is_error: false });
    expect(result?.text).toContain(`[--preload=${MARKER}] [unset]`);
    expect(result?.text).not.toContain(MODULE);
  }
);
