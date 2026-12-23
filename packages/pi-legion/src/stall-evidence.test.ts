import { afterEach, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import type { PublishInput } from "@legion/envoy-client/transport";
import { LegionDaemonApiError, type OwedInput } from "@legion/pi-shared/daemon-client";
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops";
import type { StallWatchdogTeller } from "@legion/pi-shared/stall-watchdog";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { callOf, claimOf, evidenceOf, MINUTE, SECOND, START } from "../test/stall-fixtures";
// The import below is this file's merge-base check: on the merge base there is no
// `./stall-evidence`, so every test here fails to resolve rather than passing vacuously.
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

// ---------------------------------------------------------------------------------------------
// Real processes, read from this pod's own /proc.
// ---------------------------------------------------------------------------------------------

const spawned: Bun.Subprocess[] = [];

afterEach(() => {
  for (const child of spawned.splice(0)) child.kill("SIGKILL");
});

/** The directory a case's child writes its own record of its start in, removed when the case
 * ends. */
const startedScratch = temporaryDirectories("stall-started-");

/** The directory a case names a `/proc` under and never makes one in, removed when the case
 * ends. */
const procScratch = temporaryDirectories("stall-proc-");

/** One real child of this process, with the environment the case needs, left running until the
 * case ends. `sh -c` is what makes a process of its own: a command Oh My Pi runs in its own shell
 * has none (measured). With `startedFile`, the child first writes its own reading of the clock
 * there (epoch milliseconds), its own record of a moment after it started. */
async function child(environment: Record<string, string>, startedFile?: string): Promise<number> {
  // `exec`, so the process the case reads is the one `kill` ends: a shell that forks `sleep`
  // leaves it running when the shell is killed, reparented to pid 1 (measured).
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
  // The pid is live the moment `spawn` returns, but the kernel carries the process and its
  // environment a moment later. What is awaited is that reading, not a guessed delay: this case
  // is about a real process tree, so there is no clock to fake. The command awaited is the one
  // `exec` leaves, `sleep 300` exactly: the shell's own line, `sh -c exec sleep 300`, names it
  // too and is read first (252 of 300 spawns, measured), and a reading taken while `exec` runs
  // has no argv at all, so the case would read the process as `[sh]`.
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
  const scratch = startedScratch();
  const startedFile = path.join(scratch, "started");
  const pid = await child(
    {
      PI_TOOL_CALL_ID: "toolu_stuck",
      // A credential of the kind an environment routinely holds: the reader keeps two names
      // and this is not one of them, so nothing downstream can write it anywhere.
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
  // Measurement 1: the agent's own environment is the one `/proc` will not hand it here, so the
  // reader reads other pids only.
  expect(agent?.environment).toEqual({});

  const found = scan.processes.find((candidate) => candidate.pid === pid);
  expect(found).toBeDefined();
  expect(found?.ppid).toBe(process.pid);
  expect(found?.command).toContain("sleep 300");
  // The identifier, the start time, the state and the processor time, as the kernel reports
  // them. The start time is placed by the records of the two processes, not by a clock this
  // case reads: the child started after this process recorded its own start
  // (`performance.timeOrigin`), less the second the kernel's boot moment drops (`/proc/stat`'s
  // `btime` is whole seconds), and no later than the moment the child read the clock itself.
  expect(found?.startedAt).toBeGreaterThanOrEqual(performance.timeOrigin - SECOND);
  expect(found?.startedAt).toBeLessThanOrEqual(ownRecord);
  expect(found?.state).toMatch(/^[A-Za-z]$/);
  expect(found?.cpuMs).toBeGreaterThanOrEqual(0);
  // The call its environment names, which is exactly the frame's `toolCallId` (measured).
  expect(found?.toolCallId).toBe("toolu_stuck");
  // And nothing else of that environment is kept, whatever else the process inherited.
  expect(
    Object.keys(found?.environment ?? {}).filter(
      (name) => !STALL_READ_ENVIRONMENT.some((wanted) => wanted === name)
    )
  ).toEqual([]);

  // What the evidence carries: the same processes, with no environment and no parent.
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
});

test("a machine whose /proc cannot be read records that, never an empty tree", async () => {
  const absent = path.join(procScratch(), "proc");
  const scan = await readStallProcesses({ procRoot: absent });
  expect(scan.read).toBe(false);
  if (scan.read) throw new Error("a /proc that is not there was read");
  expect(scan.reason).toContain(absent);
  // And the evidence says the same thing, rather than carrying no process at all.
  expect(stallProcessTree(scan)).toEqual({ read: false, reason: scan.reason });
  const record = stallEvidenceRecord(evidenceOf({ tree: stallProcessTree(scan) }), START, {
    session: { kind: "phase-worker", role: "tester", tree: "ACME-1000", issue: "ACME-1274" },
    claim: claimOf(),
  });
  expect(record.tree).toEqual({ read: false, reason: scan.reason });
});

// ---------------------------------------------------------------------------------------------
// The record: the tool, the digest, the start, the age, the tree.
// ---------------------------------------------------------------------------------------------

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

  // The bound is a bound, whatever it is set to, and the marker is counted against it.
  expect(boundedText("x".repeat(100), 40).length).toBe(40);
  expect(boundedText("short", 40)).toBe("short");
  // A command's many lines read as one.
  expect(stallArgumentsDigest({ command: "one\n  two\n" })).toBe('command="one\\n two\\n"');
});

// ---------------------------------------------------------------------------------------------
// A root architect's stopped ladder, reported on the daemon's typed route.
// ---------------------------------------------------------------------------------------------

interface StopReportRig {
  readonly teller: StallWatchdogTeller;
  readonly published: PublishInput[];
  readonly warnings: { readonly message: string; readonly context?: Record<string, unknown> }[];
  /** Each wait the teller asked its `sleep` for, in milliseconds; the fake resolves at once. */
  readonly waits: number[];
  /** Every question the teller asked the owed route, in order. */
  readonly asked: OwedInput[];
  /** Every stopped ladder the teller reported on the daemon's typed route, with the claim it
   * reported for. */
  readonly reported: { readonly claim: ClaimCapability; readonly report: StallStoppedReport }[];
  /** What the daemon's typed route answers every report `nextReportAnswers` does not: undefined
   * takes the report, a string throws it. */
  reportAnswer: string | undefined;
  /** What the daemon's typed route answers the next reports, one each, in order: undefined takes
   * the report, and an error is thrown as the daemon client throws it. */
  nextReportAnswers: (Error | undefined)[];
}

/** A root architect's own session, on its root, with the real teller (`./stall-teller.ts`). */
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
  // No Envoy message: the daemon turns the typed report into its own alert.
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
  // The same stop of the same call is reported once.
  await rig.teller.tellStopped(callOf(), {
    kind: "exit-cap",
    exits: 3,
    reason: "the exit cap was reached",
  });
  expect(rig.reported).toHaveLength(1);
});

// A report the daemon refuses, or a daemon that does not answer, stops nothing: the ladder goes
// on, and the refusal is one warning naming the call.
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

/** The error the daemon client throws for a connection the daemon's host refused, as a daemon that
 * restarts answers. */
function connectionRefused(): Error {
  return Object.assign(new Error("connect ECONNREFUSED 127.0.0.1:7843"), { code: "ECONNREFUSED" });
}

// A report the daemon could not be reached for is sent again on the daemon client's restart
// backoff (`retryWhileDaemonRestarts`), since the daemon queues one alert per claim, call and stop
// however often the report comes. The stop counts as told only once the daemon took it, so a later
// telling of the same stop sends nothing more. The control is a refusal that is the daemon's own
// answer (the next test): it is not sent again.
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

// A stop whose report the daemon refused is not told: it is not marked as told, so the same stop
// told again is reported again rather than taken as delivered. A refusal in the daemon's own
// words is not retried by itself, since the daemon answers the same report the same way.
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

// A daemon that predates the `stall/stopped` route answers it 404 with no code. Its warning says
// so and names the order that avoids it: the daemon moves before the plugin, and a rollback takes
// the plugin back before the daemon.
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
