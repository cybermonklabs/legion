import { afterEach, expect, spyOn, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import * as fsPromises from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import type { PublishInput } from "@legion/envoy-client/transport";
import { LegionDaemonApiError, type OwedInput } from "@legion/pi-shared/daemon-client";
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops";
import type { StallWatchdogTeller } from "@legion/pi-shared/stall-watchdog";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { until } from "@legion/test-fixtures/wait";
import { callOf, claimOf, evidenceOf, MINUTE, SECOND, START } from "../test/stall-fixtures";
import {
  boundedText,
  readStallProcesses,
  STALL_DIGEST_LIMIT,
  STALL_READ_ENVIRONMENT,
  STALL_WATCH_ENTRY,
  type StallStoppedReport,
  stallArgumentsDigest,
  stallEvidenceRecord,
  stallProcessTree,
} from "./stall-evidence";
import { createStallTeller } from "./stall-teller";

const spawned: Bun.Subprocess[] = [];

afterEach(() => {
  for (const child of spawned.splice(0)) child.kill("SIGKILL");
});

async function child(environment: Record<string, string>, startedFile?: string): Promise<number> {
  const running = Bun.spawn(
    [
      "sh",
      "-c",
      startedFile === undefined
        ? "exec sleep 300"
        : 'date +%s%3N > "$STALL_TEST_STARTED_FILE"; exec sleep 300',
    ],
    {
      env: {
        ...process.env,
        ...environment,
        ...(startedFile === undefined ? {} : { STALL_TEST_STARTED_FILE: startedFile }),
      },
      stdio: ["ignore", "ignore", "ignore"],
    }
  );
  spawned.push(running);
  await until(
    "the child in this process's tree as `sleep 300`, with the case's environment",
    async () => {
      const scan = await readStallProcesses();
      if (!scan.read) return false;
      const found = scan.processes.find((candidate) => candidate.pid === running.pid);
      return (
        found !== undefined &&
        found.environment.PI_TOOL_CALL_ID === environment.PI_TOOL_CALL_ID &&
        found.command === "sleep 300"
      );
    }
  );
  return running.pid;
}

test("the tree names every process of the agent, read from this pod's own /proc", async () => {
  const claimSecret = fixtureSecret("claim");
  const scratch = mkdtempSync(path.join(tmpdir(), "stall-started-"));
  const startedFile = path.join(scratch, "started");
  try {
    const pid = await child(
      {
        PI_TOOL_CALL_ID: "toolu_stuck",
        LEGION_CLAIM_SECRET: claimSecret,
      },
      startedFile
    );
    const ownRecord = await until("the child's own record of a moment after it started", () => {
      try {
        return Number(readFileSync(startedFile, "utf8"));
      } catch {
        return 0;
      }
    });

    const scan = await readStallProcesses();
    if (!scan.read) throw new Error(`this pod's /proc could not be read: ${scan.reason}`);
    const agent = scan.processes[0];
    expect(agent?.pid).toBe(process.pid);
    expect(agent?.environment).toEqual({});

    const found = scan.processes.find((candidate) => candidate.pid === pid);
    expect(found).toBeDefined();
    expect(found?.ppid).toBe(process.pid);
    expect(found?.command).toContain("sleep 300");
    expect(found?.startedAt).toBeGreaterThanOrEqual(performance.timeOrigin - SECOND);
    expect(found?.startedAt).toBeLessThanOrEqual(ownRecord);
    expect(found?.state).toMatch(/^[A-Za-z]$/);
    expect(found?.cpuMs).toBeGreaterThanOrEqual(0);
    expect(found?.toolCallId).toBe("toolu_stuck");
    expect(
      Object.keys(found?.environment ?? {}).filter(
        (name) => !STALL_READ_ENVIRONMENT.some((wanted) => wanted === name)
      )
    ).toEqual([]);

    const tree = stallProcessTree(scan);
    if (!tree.read) throw new Error("the tree was read and then reported unread");
    expect(JSON.stringify(tree)).not.toContain(claimSecret);
    expect(tree.processes.find((candidate) => candidate.pid === pid)).toEqual({
      pid,
      command: found?.command as string,
      startedAt: found?.startedAt as number,
      state: found?.state as string,
      cpuMs: found?.cpuMs as number,
      toolCallId: "toolu_stuck",
    });
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
});

test("a machine whose /proc cannot be read records that, never an empty tree", async () => {
  const absent = path.join(mkdtempSync(path.join(tmpdir(), "stall-proc-")), "proc");
  try {
    const scan = await readStallProcesses({ procRoot: absent });
    expect(scan.read).toBe(false);
    if (scan.read) throw new Error("a /proc that is not there was read");
    expect(scan.reason).toContain(absent);
    expect(stallProcessTree(scan)).toEqual({ read: false, reason: scan.reason });
    const record = stallEvidenceRecord(evidenceOf({ tree: stallProcessTree(scan) }), START, {
      session: { kind: "phase-worker", role: "tester", tree: "ACME-1000", issue: "ACME-1274" },
      claim: claimOf(),
    });
    expect(record.tree).toEqual({ read: false, reason: scan.reason });
  } finally {
    rmSync(path.dirname(absent), { recursive: true, force: true });
  }
});

test("a /proc listing that names each pid twice reads each process's stat once", async () => {
  const realReaddir = fsPromises.readdir;
  const listing = spyOn(fsPromises, "readdir").mockImplementation((async (
    path: Parameters<typeof realReaddir>[0]
  ) => {
    const names = await realReaddir(path);
    return [...names, ...names];
  }) as typeof realReaddir);
  const reads = spyOn(fsPromises, "readFile");
  try {
    const scan = await readStallProcesses();
    if (!scan.read) throw new Error(`this pod's /proc could not be read: ${scan.reason}`);
    const stats = reads.mock.calls
      .map(([file]) => String(file))
      .filter((file) => /^\/proc\/\d+\/stat$/.test(file));
    expect(listing).toHaveBeenCalled();
    expect(stats.length).toBeGreaterThan(0);
    expect(stats.length).toBe(new Set(stats).size);
  } finally {
    listing.mockRestore();
    reads.mockRestore();
  }
});

test("the record names the tool, the digest, the start, the age and the real tree", async () => {
  const pid = await child({ PI_TOOL_CALL_ID: "toolu_stuck" });
  const tree = stallProcessTree(await readStallProcesses());
  const at = START + 65 * MINUTE;
  const record = stallEvidenceRecord(evidenceOf({ tree }), at, {
    session: { kind: "phase-worker", role: "implementer", tree: "ACME-1000", issue: "ACME-1274" },
    claim: claimOf(),
  });

  expect(record.kind).toBe("evidence");
  expect(record.at).toBe(new Date(at).toISOString());
  expect(record.issue).toBe("ACME-1274");
  expect(record.role).toBe("implementer");
  expect(record.toolCallId).toBe("toolu_stuck");
  expect(record.tool).toBe("bash");
  expect(record.arguments).toBe('command="sleep 100000" pty=true');
  expect(record.startedAt).toBe(new Date(START).toISOString());
  expect(record.openMs).toBe(65 * MINUTE);
  expect(record.allowedMs).toBe(60 * MINUTE);
  expect(record.rule).toEqual({ kind: "bound", boundMs: 60 * MINUTE });

  if (!record.tree.read) throw new Error(`the tree was not read: ${record.tree.reason}`);
  const process = record.tree.processes.find((candidate) => candidate.pid === pid);
  expect(process?.command).toContain("sleep 300");
  expect(process?.startedAt).toMatch(/^\d{4}-\d{2}-\d{2}T/);
  expect(process?.state).toMatch(/^[A-Za-z]$/);
  expect(typeof process?.cpuMs).toBe("number");
  expect(process?.toolCallId).toBe("toolu_stuck");
});

test("the record's allowance is the call's own deadline plus the grace where it promised one", () => {
  const record = stallEvidenceRecord(
    evidenceOf({
      overdue: {
        rule: { kind: "deadline", deadlineMs: 5 * MINUTE, graceMs: 5 * MINUTE },
        openMs: 11 * MINUTE,
        pastMs: MINUTE,
      },
    }),
    START,
    { session: { kind: "controller" }, claim: undefined }
  );
  expect(record.allowedMs).toBe(10 * MINUTE);
  expect(record.session).toBe("controller");
  expect(record.issue).toBeUndefined();
  expect(record.role).toBeUndefined();
});

test("an argument far longer than the bound is cut to it rather than written whole", () => {
  const tail = "end-of-the-very-long-argument";
  const digest = stallArgumentsDigest({ command: `${"x".repeat(5_000)} ${tail}`, timeout: 0 });
  expect(digest.length).toBeLessThanOrEqual(STALL_DIGEST_LIMIT);
  expect(digest).not.toContain(tail);
  expect(digest).toContain("characters in all");
  expect(digest.startsWith('command="xxxx')).toBe(true);

  expect(boundedText("x".repeat(100), 40).length).toBe(40);
  expect(boundedText("short", 40)).toBe("short");
  expect(stallArgumentsDigest({ command: "one\n  two\n" })).toBe('command="one\\n two\\n"');
});

interface StopReportRig {
  readonly teller: StallWatchdogTeller;
  readonly published: PublishInput[];
  readonly warnings: { readonly message: string; readonly context?: Record<string, unknown> }[];
  readonly waits: number[];
  readonly asked: OwedInput[];
  readonly reported: { readonly claim: ClaimCapability; readonly report: StallStoppedReport }[];
  reportAnswer: string | undefined;
  nextReportAnswers: (Error | undefined)[];
}

function rootArchitectRig(): StopReportRig {
  const state: Omit<StopReportRig, "teller"> = {
    published: [],
    warnings: [],
    waits: [],
    asked: [],
    reported: [],
    reportAnswer: undefined,
    nextReportAnswers: [],
  };
  const teller = createStallTeller({
    now: () => START,
    session: () => ({ kind: "root-architect", tree: "ACME-1000" }),
    claim: () => claimOf({ issue: "ACME-1000", role: "architect", sessionID: "ses_root" }),
    project: "legion",
    readOwed: async (input) => {
      state.asked.push(input);
      return { owes: false, work: "" };
    },
    publisher: async (beforeSend) => async (input) => {
      beforeSend();
      state.published.push(input);
      return {};
    },
    reportStopped: async (claim, report) => {
      state.reported.push({ claim, report });
      const next =
        state.nextReportAnswers.length > 0 ? state.nextReportAnswers.shift() : state.reportAnswer;
      if (next instanceof Error) throw next;
      if (next !== undefined) throw new Error(next);
    },
    appendEntry: (customType) => {
      expect(customType).toBe(STALL_WATCH_ENTRY);
    },
    openCalls: () => [callOf()],
    log: {
      debug: () => {},
      info: () => {},
      warn: (message, context) => state.warnings.push({ message, ...(context ? { context } : {}) }),
    },
    owedBoundMs: 200,
    sleep: async (ms) => {
      state.waits.push(ms);
    },
  });
  return Object.assign(state, { teller });
}

test("a root architect's ladder that stops short is reported on the daemon's typed route, never to the controller", async () => {
  const rig = rootArchitectRig();
  await rig.teller.tellStopped(callOf(), {
    kind: "exit-cap",
    exits: 3,
    reason: "the exit cap was reached",
  });
  expect(rig.published).toEqual([]);
  expect(rig.reported).toEqual([
    {
      claim: claimOf({ issue: "ACME-1000", role: "architect", sessionID: "ses_root" }),
      report: {
        toolCallId: callOf().toolCallId,
        tool: callOf().toolName,
        stop: "exit-cap",
        exits: 3,
      },
    },
  ]);
  expect(rig.asked).toEqual([]);
  await rig.teller.tellStopped(callOf(), {
    kind: "exit-cap",
    exits: 3,
    reason: "the exit cap was reached",
  });
  expect(rig.reported).toHaveLength(1);
});

// If this test fails because it is brittle, delete it.
test("a root architect's stopped ladder whose report the daemon refuses leaves one warning", async () => {
  const rig = rootArchitectRig();
  rig.reportAnswer = "404 the daemon predates the route";
  await rig.teller.tellStopped(callOf(), {
    kind: "evidence-unwritten",
    reason: "the evidence for this call was not written",
  });
  expect(rig.published).toEqual([]);
  expect(rig.warnings).toContainEqual({
    message:
      "legion: the daemon did not take this session's stopped stall watch, so no alert was raised for it",
    context: expect.objectContaining({
      toolCallId: callOf().toolCallId,
      stop: "evidence-unwritten",
    }),
  });
});

function connectionRefused(): Error {
  return Object.assign(new Error("connect ECONNREFUSED 127.0.0.1:7843"), { code: "ECONNREFUSED" });
}

test("a stopped report the daemon could not be reached for is sent again until the daemon takes it", async () => {
  const rig = rootArchitectRig();
  rig.nextReportAnswers = [connectionRefused(), connectionRefused()];
  const stop = { kind: "exit-cap", exits: 3, reason: "the exit cap was reached" } as const;
  await rig.teller.tellStopped(callOf(), stop);
  await until("the third report, which the daemon takes", async () => rig.reported.length === 3);
  expect(rig.waits).toEqual([500, 1_000]);
  expect(rig.warnings.map((warning) => warning.message)).not.toContain(
    "legion: the daemon did not take this session's stopped stall watch, so no alert was raised for it"
  );
  await rig.teller.tellStopped(callOf(), stop);
  expect(rig.reported).toHaveLength(3);
});

test("a stopped report the daemon refuses leaves the stop untold, and the stop told again is reported again", async () => {
  const rig = rootArchitectRig();
  rig.nextReportAnswers = [new Error("the daemon refused the report")];
  const stop = {
    kind: "exit-count-unreadable",
    reason: "the stall exit count could not be read",
  } as const;
  await rig.teller.tellStopped(callOf(), stop);
  expect(rig.reported).toHaveLength(1);
  expect(rig.waits).toEqual([]);
  await rig.teller.tellStopped(callOf(), stop);
  expect(rig.reported).toHaveLength(2);
  await rig.teller.tellStopped(callOf(), stop);
  expect(rig.reported).toHaveLength(2);
});

// If this test fails because it is brittle, delete it.
test("a stopped report a daemon that predates the route answers 404 names the daemon-first order", async () => {
  const rig = rootArchitectRig();
  rig.nextReportAnswers = [
    new LegionDaemonApiError(
      "POST",
      "/legion/v1/stall/stopped",
      404,
      undefined,
      "not found",
      true,
      0
    ),
  ];
  await rig.teller.tellStopped(callOf(), {
    kind: "evidence-unwritten",
    reason: "the evidence for this call was not written",
  });
  expect(rig.warnings).toContainEqual({
    message:
      "legion: the daemon did not take this session's stopped stall watch, so no alert was raised for it",
    context: expect.objectContaining({
      stop: "evidence-unwritten",
      why: "the daemon predates the stall/stopped route: upgrade the daemon before this plugin, and roll this plugin back before the daemon",
    }),
  });
});
