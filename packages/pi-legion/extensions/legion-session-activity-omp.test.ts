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

// What the pinned Oh My Pi reports of a role session's own background work (INFRA-945), which is
// the whole input to the daemon's idle rule: a claim that reports background work keeps its pod,
// and one that reports none is released once no turn is in progress and none is due. The report
// is built from `ctx.getAsyncJobSnapshot()` (`asyncJobKinds` in packages/pi-shared/src/
// session-activity.ts) and posted to `claims/activity`, so what reaches the daemon is decided by
// the host's job manager and by nothing this repository owns — which is why only the real binary
// can say it. The three kinds of background work a role can start are each run here against the
// pin, and each is asserted either reported or not reported:
//
//   - an `async: true` `bash` job — the host's own job manager runs it, and it is reported as
//     `async-job`;
//   - a `task` subagent — the same manager runs it as a job of type `task`, and it is reported as
//     `subagent`;
//   - a named `bash` service — it is *not* reported, and this case pins that it is not. A service
//     runs outside the session's job manager, so `getAsyncJobSnapshot()` never names it and the
//     daemon cannot know it is there.
//
// The pane is a role session as a pod runs one: pi-envoy's extension and this package's root (the
// root, not extensions/legion.ts, so Oh My Pi discovers the `agents/` beside it), the role's
// LEGION_* environment against a stand-in daemon, and no `--config` overlay and no `async` or
// `bash` settings in the profile, so the pin's own `--mode rpc` defaults decide. The pane takes no NATS
// delivery of its own here, but it is given a real server all the same: a session receives only
// what its own consumer holds (dispatch://INFRA-771), so one that can open no relay subject is
// given no consumer, and its claim boot ends the session rather than running on deaf.
// LEGION_TEST_OMP names the binary and LEGION_TEST_NATS_URL the server, as in
// legion-background-subagent-omp.test.ts; a run without them skips, except on GitHub Actions,
// where ci.yaml's test-x86_64 leg supplies both (`ompNatsGuard`).
const { skip, setup } = ompNatsGuard();

/** How often the pane reads the host's snapshot of its background work: the period the case sets
 *  through `LEGION_SESSION_ACTIVITY_PERIOD_MS`, which extensions/legion.ts reads at load in place
 *  of the 5 s every deployment reads on (`SESSION_ACTIVITY_PERIOD_MS`). The service-only phase
 *  lasts `SERVICE_ONLY_MS` whatever the period, and the short period puts many readings inside
 *  it; the job's and the subagent's reports after it each wait on a reading too, so a short
 *  period is what they wait on. What the pane reads of the host is the same at any period: the
 *  period only says how soon a reading comes. */
const SESSION_ACTIVITY_PERIOD_MS = 250;

/** The readings of the pane's activity interval the case waits for after the named service's
 *  first heartbeat: the first is a reading made with the service running, which would send a
 *  report naming it if the host reported it, and the four after it are more readings with the
 *  service running. */
const READINGS_AFTER_THE_SERVICE = 5;

/** How long the service-only phase lasts from the case's sight of the service's first heartbeat:
 *  `main`'s three 5 s periods and 2 s. A report sent at the first reading after the service
 *  started has at least 12 s to reach the stand-in before the case reads every report, as on
 *  `main`. No event says that a report sent at a reading has arrived: the pane records nothing of
 *  a report it sent, and the stand-in sees one only once it is there, so only time lets a late
 *  one arrive. A report naming the service that arrived after this phase would reach the next
 *  step, which would take it for the job's. */
const SERVICE_ONLY_MS = 3 * 5_000 + 2_000;

/** The file whose timers the pane's timer record keeps: the entry that arms the activity interval
 *  (`@legion/test-fixtures/timer-record`). */
const LEGION_ENTRY = path.join(import.meta.dir, "legion.ts");

/** The pane's role, tree and issue; the stand-in daemon answers that this claim owes nothing. */
const ROLE = "implementer";
const TREE = "ACT-1";
const ISSUE = "ACT-2";

/** The registration secret the stand-in daemon answers. */
const REGISTRATION_SECRET = fixtureSecret("reg");

/**
 * The daemon's assignment, sent as the RPC prompt. Every turn of the role's own conversation
 * carries it, and nothing else the pane sends the gateway does, so it is what tells a role turn
 * from the subagent's turn and from a side request.
 */
const ASSIGNMENT = `Implement ${ISSUE}. ACT-ROLE-ASSIGNMENT.`;

/** The name of the service the case starts, which the host requires to be unique in the session. */
const SERVICE_NAME = "activity-service";

/** How long the backgrounded `bash` job sleeps: longer than the case, so it is running at every
 *  reading the case makes of what the session reports. */
const ASYNC_JOB_SECONDS = 600;

// The one row of this file starts a cold role pane (a pinned Oh My Pi binary spawning and
// registering over NATS, which reads 5-6 s) and then watches it over several of its activity
// readings, so it needs more than Bun's 5000 ms default in every mode: `bun run test`'s workers
// declare 300000 ms (`test-timeout-preload.ts`), but a run of this file alone takes no worker and
// keeps 5000 ms. It takes a guard of its own, as the cases of `legion-stall-watchdog-omp.test.ts`
// do: the row calls `useRowGuard` for the shared wait's deadline and passes the same value as
// `test`'s third argument for Bun's row kill, and the afterEach, whose cleanup kills a real Oh My
// Pi, passes it as its own hook timeout.
const COLD_PANE_GUARD_MS = 300_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

/** A Messages request's whole conversation, as one string to find texts in. */
function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

/** Whether a Messages request is the subagent's own: only its system prompt carries the body of
 *  agents/deep-worker.md, which the pane loads from this package's root. */
const isSubagentRequest = isRequestOf(
  path.resolve(import.meta.dir, "..", "agents", "deep-worker.md")
);

/**
 * Whether a Messages request is a turn of the role's own conversation: it carries the daemon's
 * assignment and is not a side turn. A side turn (pi-envoy's run-end self-check, `isSelfCheck`)
 * is an ordinary Messages request over a snapshot of that same conversation, so the assignment
 * alone would take it for a turn.
 */
function isRoleTurn(request: Request): boolean {
  if (isSubagentRequest(request) || isSelfCheck(request)) return false;
  return conversation(request).includes("ACT-ROLE-ASSIGNMENT");
}

/** One Messages request the stand-in holds until the case answers it. */
interface Held {
  readonly request: Request;
  /** Answers it, which lets the host go on with the turn. */
  reply(blocks: readonly Block[]): void;
}

/** Waits through the shared wait until `probe` returns a value; omp's exit ends it at once. */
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

/** The role pane the case runs, and what it lets the case do to it. */
interface RolePane {
  /** Every `claims/activity` report the pane has sent, in order. */
  readonly reports: LegionSessionActivityBody[];
  /** Every `claims/activity` body that was not the contract's shape, which must stay empty. */
  readonly malformed: string[];
  /** The pane's issue workspace, where the service writes its heartbeat. */
  readonly workspace: string;
  /** Waits for a held Messages request `match` accepts that the case has not taken yet. */
  next(what: string, match: (request: Request) => boolean): Promise<Held>;
  /** Waits through the shared wait until `probe` returns a value, failing at the row's deadline
   * or when omp exits. */
  until<T>(what: string, probe: () => T | undefined | Promise<T | undefined>): Promise<T>;
  /** Every timer the pane's own plugin code armed and fired so far, in the pane process's order,
   *  and the case's marks (`@legion/test-fixtures/timer-record`, a preload of the pane). */
  timerRecord(): Promise<readonly TimerStep[]>;
  /** Writes a mark named `mark` into the timer record, from the case's process. */
  markRecord(mark: string): void;
  /** The timer record from one read that holds `mark` and a stamp of the pane's writer after it,
   *  whose canary saw every timer call wrapped: a record still written after the mark. */
  recordThrough(mark: string): Promise<readonly TimerStep[]>;
}

/**
 * Starts one Legion role pane on the real Oh My Pi: pi-envoy's extension and this package's root,
 * the role's LEGION_* environment against a stand-in that is the model gateway, the daemon's
 * claim, grant, owed and activity routes and the Envoy listener. The daemon answers that the claim
 * owes nothing (`POST /legion/v1/claims/owed`), so the phase reminder (src/phase-reminder.ts)
 * puts no reminder in front of the pane, adds no turn of its own, and arms no timer once the
 * first turn has started — so the report's `phase` half is null and unchanging from then on, and
 * a report the pane sends between turns is one its background work changed. Every Messages
 * request is held for the case except a side request — the task label, a self-check, a skill's
 * routing-hint compression — which is answered at once with one word, since none of them is a
 * turn and a held one would stall the host inside the work the case is reading.
 */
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
      // The body is read through the contract's own schema: a report that is not what
      // `POST /legion/v1/claims/activity` takes would be refused by the daemon, so one here is a
      // failure of the case rather than a reading of the host.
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
    // The Envoy listener, which serves `/v1/` and nothing else: registration, the role claim, and
    // any other `/v1/` read answer with an interest. A path outside it is a route this stand-in
    // does not serve, and it is refused. A registration is answered a consumer on the session's
    // own relay subject, the one path a message reaches a session by (dispatch://INFRA-771); an
    // answer without one leaves the pane deaf and its claim boot fails.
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
  // A request still held when the case ends is answered, so the stand-in stops at once.
  cleanup.push(async () => {
    for (const request of held) request.reply([{ type: "text", text: "Case over." }]);
  });
  // No `--config` overlay and no `async` or `bash` line: the profile only maps the model roles,
  // `deep` among them, which agents/deep-worker.md asks for as `@deep`.
  await writeStandinProfile(home, base, ["  deep: standin/standin-model"]);

  const closed: { error?: unknown } = {};
  const timerRecordFile = path.join(home, "timer-record.jsonl");
  // The record of the timers extensions/legion.ts arms, as a preload of the pane's process, the
  // way legion-background-subagent-omp.test.ts installs it (the pinned binary is a compiled Bun
  // executable, which reads `BUN_OPTIONS`): the case reads from it the period the pane armed its
  // activity interval with, and each reading that interval made.
  const timerRecordPreload = bunOptionsPath(
    Bun.resolveSync("@legion/test-fixtures/timer-record-preload", import.meta.dir)
  );
  const rpc = spawnRpc(
    binary,
    {
      extensions: [
        path.resolve(import.meta.dir, "../../pi-envoy/extensions/envoy.ts"),
        // The package root, not its extension file: Oh My Pi discovers an extension package's
        // `agents/` from its root, and `deep-worker` lives there.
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
    // A record that is missing or cannot be read fails the row, never reads as empty: an empty
    // record holds no interval, and the check of the pane's period below would read a defect.
    let text: string;
    try {
      text = await readFile(timerRecordFile, "utf8");
    } catch (error) {
      throw new Error(
        `the pane's timer record ${timerRecordFile} could not be read: ${String(error)}`
      );
    }
    // Only the pane's own steps, and the case's marks: a child of the pane that is handed the
    // record's variables anyway writes under its own process id.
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

/** This file as a timing driver names its rows, from the repository's root. The case hands
 * `observeAction` its own title, the full name the driver selects it by, and asserts on what the
 * action returned once the action's time is recorded. */
const THIS_FILE = "packages/pi-legion/extensions/legion-session-activity-omp.test.ts";

/** What the case's pane showed, each part read where the case reads it: what the case asserts on,
 * and all it asserts on. */
interface SessionActivity {
  /** The model request of the role's turn after the service started. */
  readonly serviceTurn: Request;
  /** How many ticks the service had written at its first heartbeat. */
  readonly started: number;
  /** How many reports the pane had sent by the service's first heartbeat: none of them tells
   * anything of the service. */
  readonly beforeTheService: number;
  /** The timers extensions/legion.ts had armed by the service's first heartbeat, read off the
   * pane's timer record. */
  readonly armed: readonly Extract<TimerStep, { timer: number }>[];
  /** How many ticks the service had written once the service-only phase was over. */
  readonly serviceTicks: number;
  /** Every report the pane had sent once its first had come, after that phase. */
  readonly serviceReports: readonly LegionSessionActivityBody[];
  /** The first report naming the backgrounded job. */
  readonly jobReport: LegionSessionActivityBody;
  /** The first report naming the subagent. */
  readonly bothReport: LegionSessionActivityBody;
  /** How many ticks the service had written once that report came. */
  readonly laterTicks: number;
  /** Every report the pane had sent by then. */
  readonly reports: readonly LegionSessionActivityBody[];
  /** Every `claims/activity` body that was not the contract's shape, by then. */
  readonly malformed: readonly string[];
  /** How many ticks the service had written once the case answered the role's turn and the
   * subagent's request, which the case's last line prints. */
  readonly heartbeats: number;
  /** How many reports the pane had sent once that tick read was over, which the line prints too. */
  readonly reportCount: number;
}

/**
 * The whole action of the case: starts the role pane, answers its first turn with the named
 * service and waits for the service's first heartbeat, reads the timers the pane armed, waits for
 * the pane's activity readings after that heartbeat and holds the rest of the service-only phase,
 * waits for the session's first report, backgrounds a `bash` job and waits for a report naming
 * it, dispatches the subagent and waits for a report naming that, reading the service's ticks, the
 * reports and the malformed bodies at each of those points, then answers the role's turn and the
 * subagent's request and reads the ticks and the reports once more. It asserts nothing.
 */
async function observeSessionActivity(run: OmpNatsRun): Promise<SessionActivity> {
  const pane = await startRolePane(run);
  const heartbeat = path.join(pane.workspace, "service-heartbeat.log");
  /** How many ticks the service has written, which is how the case knows it is running. */
  const ticks = async (): Promise<number> => {
    try {
      return (await readFile(heartbeat, "utf8")).split("\n").filter(Boolean).length;
    } catch {
      return 0;
    }
  };

  // 1. The named service. It is a `bash` call with a `name`, which is how the host is asked for
  // a long-lived service rather than a job, and it outlives the turn that started it.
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

  // Nothing else of the session is running — the role's turn is held by the stand-in, which is
  // the host waiting on the model, not background work of the session's own. The pane reads the
  // host's snapshot once a period (`SESSION_ACTIVITY_PERIOD_MS`, which the case sets short; 5 s
  // in every deployment, extensions/legion.ts) and sends a report between turns only when the
  // reading changed, so a service the host reported would change the reading and be sent at the
  // first reading after the service's start. Whether it is reported is an absence: no state of
  // the pane says the service was read and left out. The readings themselves are in the pane's
  // timer record, though, each one a firing of the interval the pane armed at that period. So
  // the case reads from the record the timers the pane armed, and waits for
  // `READINGS_AFTER_THE_SERVICE` firings of the one interval at the period the case set after the
  // service's first heartbeat. It then holds the rest of `SERVICE_ONLY_MS` from that heartbeat,
  // for a report sent at any of the readings to arrive. Then it reads every report since. One that
  // came before the service started tells nothing of it.
  const heartbeatMark = `the service's first heartbeat (${randomUUID()})`;
  pane.markRecord(heartbeatMark);
  const armed = (await pane.recordThrough(heartbeatMark)).filter(
    (step): step is Extract<TimerStep, { timer: number }> =>
      "timer" in step && step.from.startsWith(`${LEGION_ENTRY}:`)
  );
  const readingIntervals = armed.filter((step) => step.delayMs === SESSION_ACTIVITY_PERIOD_MS);
  // Without exactly one interval at the case's period, the case's check of `armed` fails, and no
  // firing of a timer that is not there is waited for until the row's deadline.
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
  // The pane sends its first report once a period, which a loaded machine stretches, so the
  // case waits for that report rather than reading it is already there.
  await pane.until("the session's first activity report", () =>
    pane.reports.length > 0 ? pane.reports.length : undefined
  );
  const serviceReports = [...pane.reports];

  // 2. The backgrounded job, which the host's own job manager runs and the pane reports.
  serviceTurn.reply([call("bash", { command: `sleep ${ASYNC_JOB_SECONDS}`, async: true })]);
  const jobTurn = await pane.next("the role's turn after the job was backgrounded", isRoleTurn);
  const jobReport = await pane.until("a report naming the backgrounded job", () =>
    pane.reports.find((report) => report.backgroundWork.kinds.includes(ASYNC_JOB_KIND))
  );

  // 3. The subagent, which the same manager runs as a job of type `task`. Its own Messages
  // request is held, so the job is still running at every reading below.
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

    // 1. The named service: the role's turn after it carries the service's name.
    expect(conversation(serviceTurn)).toContain(SERVICE_NAME);
    // The pane armed its activity interval at the period the case set, since a pane that kept its
    // own 5 s would make the short wait for its readings prove nothing.
    const readingIntervals = armed.filter((step) => step.delayMs === SESSION_ACTIVITY_PERIOD_MS);
    expect(
      readingIntervals,
      `the timers extensions/legion.ts armed, of which one alone, the activity interval, is to be at the ${SESSION_ACTIVITY_PERIOD_MS} ms the case set: ${JSON.stringify(armed)}`
    ).toHaveLength(1);
    // The service is running all the while: it wrote a heartbeat after its first, and more by the
    // end.
    expect(serviceTicks).toBeGreaterThan(started);
    for (const report of serviceReports.slice(beforeTheService)) {
      expect(report.backgroundWork).toEqual({ running: false, kinds: [] });
    }
    // What the daemon holds while the service runs: a session running no background work, which
    // is a pod it may release. The service is invisible to `getAsyncJobSnapshot()`, so it is not
    // the host's to report.
    expect(serviceReports.at(-1)?.backgroundWork).toEqual({ running: false, kinds: [] });

    // 2. The backgrounded job. Exactly the one kind: the service is still running and still adds
    // nothing.
    expect(jobReport.backgroundWork).toEqual({ running: true, kinds: [ASYNC_JOB_KIND] });

    // 3. The subagent. Both the host's own kinds, and still nothing of the service, which is
    // running throughout.
    expect(bothReport.backgroundWork).toEqual({
      running: true,
      kinds: [ASYNC_JOB_KIND, SUBAGENT_KIND],
    });
    expect(laterTicks).toBeGreaterThan(serviceTicks);

    // Nothing the pane sent named a kind the host did not run: the service never appears under a
    // name of its own either.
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
