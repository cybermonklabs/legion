import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import {
  LegionActivityRequest,
  type LegionSessionActivityBody,
} from "@legion/contracts/legion-api";
import { ASYNC_JOB_KIND, SUBAGENT_KIND } from "@legion/pi-shared/session-activity";
import {
  type Block,
  bunOptionsPath,
  type Cleanup,
  call,
  deliveryFor,
  isRequestOf,
  isSelfCheck,
  messageStream,
  type OmpNatsRun,
  ompNatsGuard,
  ompRoot,
  type Request,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import {
  markIndex,
  markRecord,
  stampAfter,
  stepsOf,
  TIMER_APIS,
  TIMER_RECORD_FILE,
  TIMER_RECORD_ROOTS,
  type TimerStep,
} from "@legion/test-fixtures/timer-record";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { span, until } from "@legion/test-fixtures/wait";

const { skip, setup } = ompNatsGuard();

const SESSION_ACTIVITY_PERIOD_MS = 250;

const READINGS_AFTER_THE_SERVICE = 5;

const SERVICE_ONLY_MS = 3 * 5_000 + 2_000;

const LEGION_ENTRY = path.join(import.meta.dir, "legion.ts");

const ROLE = "implementer";
const TREE = "ACT-1";
const ISSUE = "ACT-2";

const REGISTRATION_SECRET = fixtureSecret("reg");

const ASSIGNMENT = `Implement ${ISSUE}. ACT-ROLE-ASSIGNMENT.`;

const SERVICE_NAME = "activity-service";

const ASYNC_JOB_SECONDS = 600;

const COLD_PANE_GUARD_MS = 300_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

const isSubagentRequest = isRequestOf(
  path.resolve(import.meta.dir, "..", "agents", "deep-worker.md")
);

function isRoleTurn(request: Request): boolean {
  if (isSubagentRequest(request) || isSelfCheck(request)) return false;
  return conversation(request).includes("ACT-ROLE-ASSIGNMENT");
}

interface Held {
  readonly request: Request;
  reply(blocks: readonly Block[]): void;
}

async function waitFor<T>(
  what: string,
  probe: () => T | undefined | Promise<T | undefined>,
  closed: { readonly error?: unknown }
): Promise<T> {
  const answered = await until(what, async () => {
    if (closed.error !== undefined) throw closed.error;
    const value = await probe();
    return value === undefined ? undefined : { value };
  });
  return answered.value;
}

interface RolePane {
  readonly reports: LegionSessionActivityBody[];
  readonly malformed: string[];
  readonly workspace: string;
  next(what: string, match: (request: Request) => boolean): Promise<Held>;
  until<T>(what: string, probe: () => T | undefined | Promise<T | undefined>): Promise<T>;
  timerRecord(): Promise<readonly TimerStep[]>;
  markRecord(mark: string): void;
  recordThrough(mark: string): Promise<readonly TimerStep[]>;
}

async function startRolePane(run: OmpNatsRun): Promise<RolePane> {
  const { binary, nats } = run;
  const registered: Record<string, unknown> = JSON.parse(
    await readFile(
      path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/register.json"),
      "utf8"
    )
  );
  const { home, workspace, sessions } = await ompRoot(binary, "legion-activity-", cleanup);

  const held: Held[] = [];
  const reports: LegionSessionActivityBody[] = [];
  const malformed: string[] = [];
  let sides = 0;
  let grants = 0;
  const { requests, base } = serveStandin(cleanup, async (url, body) => {
    if (url.pathname === "/anthropic/v1/messages") {
      const request: Request = { path: url.pathname, body };
      if (!isSubagentRequest(request) && !isRoleTurn(request)) {
        sides += 1;
        return new Response(
          messageStream([{ type: "text", text: "PROCEEDING" }], `side_${sides}`),
          { headers: { "content-type": "text/event-stream" } }
        );
      }
      const answer = Promise.withResolvers<string>();
      const index = held.length;
      held.push({
        request,
        reply(blocks) {
          answer.resolve(messageStream(blocks, `msg_${index}`));
        },
      });
      return new Response(await answer.promise, {
        headers: { "content-type": "text/event-stream" },
      });
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === "/legion/v1/claims/register") {
      return Response.json({
        ...registered,
        claimToken: `legion-act-${ISSUE.toLowerCase()}-${ROLE}`,
        tree: TREE,
        issue: ISSUE,
        role: ROLE,
        generation: 1,
        secret: REGISTRATION_SECRET,
      });
    }
    if (url.pathname === "/legion/v1/claims/ready") return new Response(null, { status: 204 });
    if (url.pathname === "/legion/v1/claims/activity") {
      const parsed = LegionActivityRequest.safeParse(body);
      if (parsed.success) reports.push(parsed.data.activity);
      else malformed.push(JSON.stringify(body));
      return new Response(null, { status: 204 });
    }
    if (url.pathname === "/legion/v1/grants") {
      grants += 1;
      return Response.json({ grantId: `act-grant-${grants}`, expiresAt: "2099-01-01T00:00:00Z" });
    }
    if (url.pathname === "/legion/v1/claims/owed") return Response.json({ owes: false, work: "" });
    if (url.pathname.startsWith("/legion/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    if (!url.pathname.startsWith("/v1/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    return Response.json({
      session_id: typeof body.session_id === "string" ? body.session_id : "",
      machine_id: "act-machine",
      dir: workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, "ses_act"),
    });
  });
  cleanup.push(async () => {
    for (const request of held) request.reply([{ type: "text", text: "Case over." }]);
  });
  await writeStandinProfile(home, base, ["  deep: standin/standin-model"]);

  const closed: { error?: unknown } = {};
  const timerRecordFile = path.join(home, "timer-record.jsonl");
  const timerRecordPreload = bunOptionsPath(
    Bun.resolveSync("@legion/test-fixtures/timer-record-preload", import.meta.dir)
  );
  const rpc = spawnRpc(
    binary,
    {
      extensions: [
        path.resolve(import.meta.dir, "../../pi-envoy/extensions/envoy.ts"),
        path.resolve(import.meta.dir, ".."),
      ],
      home,
      workspace,
      sessions,
      env: {
        ENVOY_URL: base,
        ENVOY_NATS_URL: nats,
        LEGION_DAEMON_URL: base,
        LEGION_ROLE: ROLE,
        LEGION_TREE: TREE,
        LEGION_ISSUE: ISSUE,
        LEGION_GENERATION: "1",
        LEGION_PROJECT: "act",
        LEGION_BOOT_TOKEN: "act-boot",
        LEGION_STATE_DIR: path.join(workspace, ".state"),
        LEGION_WORKSPACE: workspace,
        LEGION_SESSION_ACTIVITY_PERIOD_MS: String(SESSION_ACTIVITY_PERIOD_MS),
        [TIMER_RECORD_FILE]: timerRecordFile,
        [TIMER_RECORD_ROOTS]: import.meta.dir,
        BUN_OPTIONS: `--preload ${timerRecordPreload}`,
      },
      onFrame: () => undefined,
    },
    cleanup
  );
  rpc.closed.catch((error: unknown) => {
    closed.error = error;
  });
  rpc.send({ type: "prompt", message: ASSIGNMENT });

  await waitFor(
    "the pane's registration with the Envoy listener",
    () => requests.find((request) => request.path === "/v1/interests/subscribe"),
    closed
  );

  const taken = new Set<Held>();
  const timerRecord = async (): Promise<readonly TimerStep[]> => {
    let text: string;
    try {
      text = await readFile(timerRecordFile, "utf8");
    } catch (error) {
      throw new Error(
        `the pane's timer record ${timerRecordFile} could not be read: ${String(error)}`
      );
    }
    return stepsOf(
      completeLines(text).map((line) => JSON.parse(line) as unknown),
      rpc.pid
    ) as TimerStep[];
  };
  return {
    reports,
    malformed,
    workspace,
    async next(what, match) {
      const request = await waitFor(
        what,
        () => held.find((candidate) => !taken.has(candidate) && match(candidate.request)),
        closed
      );
      taken.add(request);
      return request;
    },
    until: (what, probe) => waitFor(what, probe, closed),
    timerRecord,
    markRecord: (mark) => markRecord(timerRecordFile, mark),
    async recordThrough(mark) {
      const { steps, stamp } = await waitFor(
        `the pane's timer record to be written after the mark ${JSON.stringify(mark)} (a ` +
          "record whose writer stopped, or a read that returns an old copy, never is)",
        async () => {
          const read = await timerRecord();
          const after = stampAfter(read, markIndex(read, mark));
          return markIndex(read, mark) >= 0 && after !== undefined
            ? { steps: read, stamp: after }
            : undefined;
        },
        closed
      );
      const unseen = TIMER_APIS.filter((api) => !stamp.canary.includes(api));
      if (unseen.length > 0) {
        throw new Error(
          "the pane's timer record holds no canary, so its timer wrapping is not installed: " +
            `the stamp after ${JSON.stringify(mark)} saw no canary through ${unseen.join(", ")}`
        );
      }
      return steps;
    },
  };
}

const THIS_FILE = "packages/pi-legion/extensions/legion-session-activity-omp.test.ts";

interface SessionActivity {
  readonly serviceTurn: Request;
  readonly started: number;
  readonly beforeTheService: number;
  readonly armed: readonly Extract<TimerStep, { timer: number }>[];
  readonly serviceTicks: number;
  readonly serviceReports: readonly LegionSessionActivityBody[];
  readonly jobReport: LegionSessionActivityBody;
  readonly bothReport: LegionSessionActivityBody;
  readonly laterTicks: number;
  readonly reports: readonly LegionSessionActivityBody[];
  readonly malformed: readonly string[];
  readonly heartbeats: number;
  readonly reportCount: number;
}

async function observeSessionActivity(run: OmpNatsRun): Promise<SessionActivity> {
  const pane = await startRolePane(run);
  const heartbeat = path.join(pane.workspace, "service-heartbeat.log");
  const ticks = async (): Promise<number> => {
    try {
      return (await readFile(heartbeat, "utf8")).split("\n").filter(Boolean).length;
    } catch {
      return 0;
    }
  };

  const first = await pane.next("the role's first turn", isRoleTurn);
  first.reply([
    call("bash", {
      command: `while true; do printf 'tick\\n' >> ${JSON.stringify(heartbeat)}; sleep 0.2; done`,
      name: SERVICE_NAME,
    }),
  ]);
  const serviceTurn = await pane.next("the role's turn after the service started", isRoleTurn);
  const started = await pane.until("the service's first heartbeat", async () =>
    (await ticks()) > 0 ? await ticks() : undefined
  );
  const serviceSeenAt = Date.now();
  const beforeTheService = pane.reports.length;

  const heartbeatMark = `the service's first heartbeat (${randomUUID()})`;
  pane.markRecord(heartbeatMark);
  const armed = (await pane.recordThrough(heartbeatMark)).filter(
    (step): step is Extract<TimerStep, { timer: number }> =>
      "timer" in step && step.from.startsWith(`${LEGION_ENTRY}:`)
  );
  const readingIntervals = armed.filter((step) => step.delayMs === SESSION_ACTIVITY_PERIOD_MS);
  if (readingIntervals.length === 1) {
    const readingTimer = readingIntervals[0]?.timer;
    await pane.until(
      `${READINGS_AFTER_THE_SERVICE} of the pane's activity readings after the service's first heartbeat`,
      async () => {
        const steps = await pane.timerRecord();
        const readings = steps
          .slice(markIndex(steps, heartbeatMark) + 1)
          .filter((step) => "fired" in step && step.fired === readingTimer).length;
        return readings >= READINGS_AFTER_THE_SERVICE ? readings : undefined;
      }
    );
  }
  await span(
    Math.max(0, serviceSeenAt + SERVICE_ONLY_MS - Date.now()),
    "a report sent at one of those readings may still be on its way to the stand-in, and one naming the service is an absence of nothing the pane can signal: only time lets it arrive"
  );
  const serviceTicks = await ticks();
  await pane.until("the session's first activity report", () =>
    pane.reports.length > 0 ? pane.reports.length : undefined
  );
  const serviceReports = [...pane.reports];

  serviceTurn.reply([call("bash", { command: `sleep ${ASYNC_JOB_SECONDS}`, async: true })]);
  const jobTurn = await pane.next("the role's turn after the job was backgrounded", isRoleTurn);
  const jobReport = await pane.until("a report naming the backgrounded job", () =>
    pane.reports.find((report) => report.backgroundWork.kinds.includes(ASYNC_JOB_KIND))
  );

  jobTurn.reply([
    call("task", {
      context: `The scratch check of ${ISSUE}.`,
      tasks: [
        {
          name: "DeepWorker",
          agent: "deep-worker",
          task: "Run the scratch check in the workspace and report what it printed.",
          solutionSpace: "one check: the command is given",
        },
      ],
    }),
  ]);
  const subagent = await pane.next("the subagent's own model request", isSubagentRequest);
  const dispatched = await pane.next("the role's turn after the task call", isRoleTurn);
  const bothReport = await pane.until("a report naming the subagent", () =>
    pane.reports.find((report) => report.backgroundWork.kinds.includes(SUBAGENT_KIND))
  );
  const laterTicks = await ticks();
  const reports = [...pane.reports];
  const malformed = [...pane.malformed];

  dispatched.reply([{ type: "text", text: "The worker is running; I will wait for its result." }]);
  subagent.reply([{ type: "text", text: "ACT-SUBAGENT-REPORT: the scratch check passed." }]);
  const heartbeats = await ticks();
  return {
    serviceTurn: serviceTurn.request,
    started,
    beforeTheService,
    armed,
    serviceTicks,
    serviceReports,
    jobReport,
    bothReport,
    laterTicks,
    reports,
    malformed,
    heartbeats,
    reportCount: pane.reports.length,
  };
}

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "what a role session reports of its background work on the real Oh My Pi: a backgrounded bash job and a task subagent reach the daemon, a named bash service does not",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const {
      serviceTurn,
      started,
      beforeTheService,
      armed,
      serviceTicks,
      serviceReports,
      jobReport,
      bothReport,
      laterTicks,
      reports,
      malformed,
      heartbeats,
      reportCount,
    } = await observeAction(
      {
        file: THIS_FILE,
        name: "what a role session reports of its background work on the real Oh My Pi: a backgrounded bash job and a task subagent reach the daemon, a named bash service does not",
      },
      () => observeSessionActivity(run)
    );

    expect(conversation(serviceTurn)).toContain(SERVICE_NAME);
    const readingIntervals = armed.filter((step) => step.delayMs === SESSION_ACTIVITY_PERIOD_MS);
    expect(
      readingIntervals,
      `the timers extensions/legion.ts armed, of which one alone, the activity interval, is to be at the ${SESSION_ACTIVITY_PERIOD_MS} ms the case set: ${JSON.stringify(armed)}`
    ).toHaveLength(1);
    expect(serviceTicks).toBeGreaterThan(started);
    for (const report of serviceReports.slice(beforeTheService)) {
      expect(report.backgroundWork).toEqual({ running: false, kinds: [] });
    }
    expect(serviceReports.at(-1)?.backgroundWork).toEqual({ running: false, kinds: [] });

    expect(jobReport.backgroundWork).toEqual({ running: true, kinds: [ASYNC_JOB_KIND] });

    expect(bothReport.backgroundWork).toEqual({
      running: true,
      kinds: [ASYNC_JOB_KIND, SUBAGENT_KIND],
    });
    expect(laterTicks).toBeGreaterThan(serviceTicks);

    const kinds = new Set(reports.flatMap((report) => report.backgroundWork.kinds));
    expect([...kinds].sort()).toEqual([ASYNC_JOB_KIND, SUBAGENT_KIND]);
    expect(malformed).toEqual([]);

    console.error(
      `the backgrounded bash job reported ${JSON.stringify(jobReport.backgroundWork.kinds)}; ` +
        `the task subagent brought the report to ${JSON.stringify(bothReport.backgroundWork.kinds)}; ` +
        `the named bash service wrote ${heartbeats} heartbeats and was reported by nothing, ` +
        `across ${reportCount} reports`
    );
  },
  COLD_PANE_GUARD_MS
);
