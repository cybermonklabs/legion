import { afterEach, expect, test } from "bun:test";
import { mkdirSync, readFileSync, statSync } from "node:fs";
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

const PACKAGE_ROOT = path.resolve(import.meta.dir, "..");
const MODULE = path.join(PACKAGE_ROOT, "preload", "not-dumpable.ts");
const REPORT = path.join(import.meta.dir, "not-dumpable-report.ts");
const MARKER = path.join(import.meta.dir, "not-dumpable-marker.ts");
const IGNORED_SET = path.join(import.meta.dir, "ignored-set-dumpable-preload.ts");
const NOT_DUMPABLE_PARENT = "LEGION_NOT_DUMPABLE_PARENT";
const PRINT_NAMES =
  'printf "[%s] [%s]" "$(printenv BUN_OPTIONS || echo unset)" "$(printenv LEGION_NOT_DUMPABLE_PARENT || echo unset)"';
// runAgent's agent also starts with the launch envelope's names: the report and data descriptor
// numbers, and a marker copied from this test process, which is live but is never the agent or its
// child, so it must change no process's dumpability.
const PRINT_LAUNCH_NAMES =
  'printf "[%s] [%s] [%s] [%s] [%s]" "$(printenv BUN_OPTIONS || echo unset)" "$(printenv LEGION_NOT_DUMPABLE_PARENT || echo unset)" "$(printenv LEGION_LAUNCHED_AGENT || echo unset)" "$(printenv LEGION_LAUNCH_REPORT_FD || echo unset)" "$(printenv LEGION_LAUNCH_DATA_FD || echo unset)"';

const notLinux = process.platform !== "linux";
const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";

const ownStat = notLinux ? "" : readFileSync("/proc/self/stat", "utf8");
const LAUNCH_INPUT = {
  LEGION_LAUNCHED_AGENT: `${process.pid}:${ownStat.slice(ownStat.lastIndexOf(") ") + 2).split(" ")[19]}`,
  LEGION_LAUNCH_REPORT_FD: "3",
  LEGION_LAUNCH_DATA_FD: "4",
};
const LAUNCH_REMOVED = {
  LEGION_LAUNCHED_AGENT: null,
  LEGION_LAUNCH_REPORT_FD: null,
  LEGION_LAUNCH_DATA_FD: null,
};

const work = temporaryDirectory("not-dumpable-preload");
const cleanup: Cleanup = [];
afterEach(async () => {
  const failures: unknown[] = [];
  for (const step of cleanup.splice(0).reverse()) {
    try {
      await step();
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) {
    throw new AggregateError(failures, `${failures.length} cleanup steps failed`, {
      cause: failures[0],
    });
  }
});

interface Run {
  readonly exit: number;
  readonly stderr: string;
  readonly report?: NotDumpableReport;
}

async function runAgent(bunOptions: string): Promise<Run> {
  const home = path.join(work, "home");
  mkdirSync(home, { recursive: true });
  const child = Bun.spawn([process.execPath, REPORT, PRINT_LAUNCH_NAMES], {
    cwd: work,
    env: {
      ...bunCacheOff,
      PATH: "/usr/local/bin:/usr/bin:/bin",
      HOME: home,
      BUN_OPTIONS: bunOptions,
      [NOT_DUMPABLE_PARENT]: String(process.pid),
      ...LAUNCH_INPUT,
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

function reportOf(run: Run): NotDumpableReport {
  expect({ exit: run.exit, stderr: run.exit === 0 ? "" : run.stderr }).toEqual({
    exit: 0,
    stderr: "",
  });
  return run.report as NotDumpableReport;
}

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

const NEITHER = "[unset] [unset] [unset] [unset] [unset]";

test.skipIf(notLinux)(
  "the agent: a Bun process whose parent is the pid LEGION_NOT_DUMPABLE_PARENT names is not dumpable, and drops the module's word and the variable, keeping --smol",
  async () => {
    const options = `--smol --preload=${bunOptionsPath(MODULE)}`;
    const report = reportOf(await runAgent(options));
    expect(report.ppid).toBe(process.pid);
    expectNotDumpableOwners("agent", report);
    const kept = { BUN_OPTIONS: "--smol", LEGION_NOT_DUMPABLE_PARENT: null, ...LAUNCH_REMOVED };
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
      nodeChildProcess: { status: 0, out: "[--smol] [unset] [unset] [unset] [unset]" },
      bunSpawnProcessEnv: { status: 0, out: "[--smol] [unset] [unset] [unset] [unset]" },
    });
  }
);

test.skipIf(notLinux)(
  "the agent keeps the rest of BUN_OPTIONS as the pod wrote it, a quoted value's run of spaces included",
  async () => {
    const other = "--smol --title='legion  agent'";
    const report = reportOf(await runAgent(`${other} --preload=${bunOptionsPath(MODULE)}`));
    expect(report.dumpable).toBe(0);
    const kept = { BUN_OPTIONS: other, LEGION_NOT_DUMPABLE_PARENT: null, ...LAUNCH_REMOVED };
    expect({ processEnv: report.processEnv, cEnv: report.cEnv }).toEqual({
      processEnv: kept,
      cEnv: kept,
    });
  }
);

test.skipIf(notLinux)(
  "the agent does not start when prctl(PR_SET_DUMPABLE, 0) leaves it dumpable, naming the 1 it read",
  async () => {
    const run = await runAgent(
      `--smol --preload=${bunOptionsPath(IGNORED_SET)} --preload=${bunOptionsPath(MODULE)}`
    );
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
    const kept = { BUN_OPTIONS: "--smol", LEGION_NOT_DUMPABLE_PARENT: null, ...LAUNCH_REMOVED };
    expect({
      ppid: grandchild.ppid,
      handed: grandchild.handed,
      dumpable: grandchild.dumpable,
      statusOwner: grandchild.statusOwner,
      procOwner: grandchild.procOwner,
      processEnv: grandchild.processEnv,
      cEnv: grandchild.cEnv,
    }).toEqual({
      ppid: pid,
      handed: {
        BUN_OPTIONS: options,
        LEGION_NOT_DUMPABLE_PARENT: String(process.pid),
        ...LAUNCH_INPUT,
      },
      dumpable: 1,
      statusOwner: grandchild.uid,
      procOwner: grandchild.uid,
      processEnv: kept,
      cEnv: kept,
    });
  }
);

test.skipIf(notLinux)(
  "a Bun process that is not dumpable reads its own status, fd and maps, and starts and waits for a child",
  async () => {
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

interface Marker {
  readonly pid: number;
  readonly execPath: string;
  readonly dumpable: number;
  readonly statusOwner: number;
  readonly procOwner: number;
}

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
          [NOT_DUMPABLE_PARENT]: String(process.pid),
          NOT_DUMPABLE_MARKER_FILE: marker,
        },
        onFrame: () => {
          if (atFirstFrame !== undefined) return;
          try {
            atFirstFrame = readFileSync(marker, "utf8");
          } catch (error) {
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
    expect(result).toMatchObject({ is_error: false });
    expect(result?.text).toContain(`[--preload=${MARKER}] [unset]`);
    expect(result?.text).not.toContain(MODULE);
  }
);
