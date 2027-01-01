import { afterEach, expect, test } from "bun:test";
import { readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { call } from "@legion/pi-shared/test/omp-harness";
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { span } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { admissionAnswer, admissionRequest } from "../test/admission-socket-client";
import {
  type CardSession,
  createCardDeliveryFixture,
  type Turn,
  text,
} from "../test/card-delivery-fixture";

const { cleanupRow, skip, startSession } = createCardDeliveryFixture();
afterEach(cleanupRow);

const socketScratch = temporaryDirectories("admit-omp", {
  root: socketRoot("admission OMP test", (root) =>
    socketPathRefusal(join(root, "admit-omp-XXXXXX", "s"))
  ),
});

// How long the row watches a real host for a turn the closed admission must hold.
const HOLD_WINDOW_MS = 3_000;

// Long enough that no Envoy registration timer of the top-level session comes before the
// subagent's, whether or not the host counts that timer.
const QUIET_HEARTBEAT = { ENVOY_HEARTBEAT_MS: "86400000" };

const HostSchema = z.object({ pendingWork: z.boolean() });

const ArmedSchema = z.object({ before: z.number(), after: z.number() });

function conversation(turn: Turn): string {
  return JSON.stringify(turn.request.body.messages ?? null);
}

// The probe reads the host's API on its own, so which rows run never depends on what pi-envoy
// answers.
function hostProbe(report: string): string {
  return `export default function (pi) {
  pi.on("session_start", async (_event, ctx) => {
    await Bun.write(${JSON.stringify(report)}, JSON.stringify({ pendingWork: typeof ctx.pendingWork === "function" }));
  });
}
`;
}

function timerExtension(armed: string, sessions: "main" | "sub"): string {
  return `export default function (pi) {
  pi.on("session_start", async (_event, ctx) => {
    if ((ctx.agent?.kind ?? "main") !== ${JSON.stringify(sessions)}) return;
    const before = Date.now();
    ctx.setTimeout(() => {}, 600000);
    await Bun.write(${JSON.stringify(armed)}, JSON.stringify({ before, after: Date.now() }));
  });
}
`;
}

async function bootActor(
  extensions: readonly string[] = [],
  env: Readonly<Record<string, string>> = {}
): Promise<{ readonly session: CardSession; readonly socket: string }> {
  const socket = join(socketScratch(), "s");
  const session = await startSession({
    answerNonToolCalls: true,
    env: { AGENT_ADMISSION_SOCKET: socket, ...env },
    extensions,
  });
  return { session, socket };
}

async function hostHasPendingWork(): Promise<boolean> {
  const directory = socketScratch();
  const report = join(directory, "host.json");
  const probe = join(directory, "host-probe.ts");
  await writeFile(probe, hostProbe(report));
  try {
    const { session } = await bootActor([probe]);
    await session.until("the host probe's report", async () =>
      (await Bun.file(report).exists()) ? true : undefined
    );
    return HostSchema.parse(JSON.parse(await readFile(report, "utf8"))).pendingWork;
  } finally {
    await cleanupRow();
  }
}

async function armedAt(session: CardSession, armed: string) {
  await session.until("the timer extension to arm", async () =>
    (await Bun.file(armed).exists()) ? true : undefined
  );
  return ArmedSchema.parse(JSON.parse(await readFile(armed, "utf8")));
}

async function attached(session: CardSession, socket: string): Promise<void> {
  await session.until("the mailbox to attach", async () => {
    // The socket listens once the session has started; until then the path has nothing on it.
    const status = await admissionRequest(socket, "status").catch(() => undefined);
    return status?.mailbox_attached === true ? true : undefined;
  });
}

const reportsWork = skip ? false : await hostHasPendingWork();
if (!skip) {
  console.log(
    reportsWork
      ? "admission-omp: this Oh My Pi has ctx.pendingWork(), so the row for a host without it skips"
      : "admission-omp: this Oh My Pi has no ctx.pendingWork(), so the rows that need it skip"
  );
}

test.skipIf(skip || reportsWork)(
  "admission answers status_unavailable and stays open on a host without ctx.pendingWork()",
  async () => {
    const { session, socket } = await bootActor();
    await session.settled();
    const unavailable = '{"error":"status_unavailable"}\n';
    expect(await admissionAnswer(socket, "status")).toBe(unavailable);
    expect(await admissionAnswer(socket, "close")).toBe(unavailable);
    const card = await session.card("unavailable");
    const turn = await session.nextTurn("the turn the card starts while admission stays open");
    expect(conversation(turn)).toContain(card);
    turn.reply([text("Read the card.")]);
    await session.settled();
  }
);

test.skipIf(skip || !reportsWork)(
  "admission close holds a card from its turn until open on a host that reports pending work",
  async () => {
    const { session, socket } = await bootActor();
    await session.settled();
    await attached(session, socket);
    // Envoy's heartbeat may or may not be a timer the host manages, so the deadline is a time or
    // null; every other field is fixed.
    expect(await admissionAnswer(socket, "close")).toMatch(
      /^\{"turn_running":false,"background_jobs":0,"earliest_wakeup":(null|[1-9]\d*),"mailbox_attached":true,"input_since_close":false\}\n$/
    );
    // While admission is closed the relay answers the frame with nothing, so the stand-in
    // listener keeps sending it until open; `card` settles only once the session takes it.
    let answered = false;
    const carding = session.card("held");
    carding.then(
      () => {
        answered = true;
      },
      () => undefined
    );
    await span(
      HOLD_WINDOW_MS,
      "no event marks a card as held, and on this host the control build that ignores close " +
        "answers the frame and its turn reaches the stand-in inside this span"
    );
    expect(answered).toBe(false);
    expect(session.turns).toHaveLength(0);
    expect(await admissionRequest(socket, "status")).toMatchObject({
      turn_running: false,
      input_since_close: true,
    });

    await admissionRequest(socket, "open");
    const card = await carding;
    const turn = await session.nextTurn("the turn the held card starts after open");
    expect(conversation(turn)).toContain(card);
    turn.reply([text("Read the held card.")]);
    await session.settled();
  }
);

test.skipIf(skip || !reportsWork)(
  "admission reports a timer the host manages as earliest_wakeup",
  async () => {
    const directory = socketScratch();
    const armed = join(directory, "armed.json");
    const timer = join(directory, "timer.ts");
    await writeFile(timer, timerExtension(armed, "main"));
    const { session, socket } = await bootActor([timer], QUIET_HEARTBEAT);
    await session.settled();
    const { before, after } = await armedAt(session, armed);
    await attached(session, socket);
    const wake = (await admissionRequest(socket, "status")).earliest_wakeup;
    expect(wake).toBeGreaterThanOrEqual(before + 600_000);
    expect(wake).toBeLessThanOrEqual(after + 600_000);
    expect((await admissionRequest(socket, "close")).earliest_wakeup).toBe(wake);
    await admissionRequest(socket, "open");
  }
);

test.skipIf(skip || !reportsWork)(
  "an idle subagent that owns the actor's only timer sets earliest_wakeup",
  async () => {
    const directory = socketScratch();
    const armed = join(directory, "armed.json");
    const timer = join(directory, "child-timer.ts");
    await writeFile(timer, timerExtension(armed, "sub"));
    const { session, socket } = await bootActor([timer], QUIET_HEARTBEAT);
    await session.settled();
    await attached(session, socket);
    const prompt = "Start the helper.";
    const assignment = "Say that you are done.";
    await session.command({ type: "prompt", message: prompt });
    const first = await session.nextTurn("the parent's first model request");
    first.reply([
      call("task", {
        i: "Starting helper",
        context: "This task has its own conversation.",
        tasks: [{ name: "Helper", task: assignment, solutionSpace: "Say done." }],
      }),
    ]);
    const child = await session.nextTurn(
      "the helper's first model request",
      (turn) => conversation(turn).includes(assignment) && !conversation(turn).includes(prompt)
    );
    const { before, after } = await armedAt(session, armed);
    child.reply([text("Done.")]);
    // Oh My Pi may answer the task call at once and bring the helper's answer in a later turn, so
    // the row answers every later model request, the parent's and the helper's, until the actor
    // is idle. The helper then stays live and idle with its timer.
    const answered = new Set([first.index, child.index]);
    const idle = await session.until("the actor to be idle", async () => {
      for (const turn of session.turns) {
        if (answered.has(turn.index)) continue;
        answered.add(turn.index);
        turn.reply([text(conversation(turn).includes(prompt) ? "The helper is done." : "Done.")]);
      }
      const status = await admissionRequest(socket, "status");
      return status.turn_running || status.background_jobs > 0 ? undefined : status;
    });
    expect(idle.earliest_wakeup).toBeGreaterThanOrEqual(before + 600_000);
    expect(idle.earliest_wakeup).toBeLessThanOrEqual(after + 600_000);
  }
);

test.skipIf(skip || !reportsWork)(
  "admission counts a subagent's background job as the actor's",
  async () => {
    const { session, socket } = await bootActor();
    await session.settled();
    const assignment = "Start the background job.";
    const childTurn = (turn: Turn) =>
      conversation(turn).includes(assignment) &&
      !conversation(turn).includes("Start the job runner.");
    await session.command({ type: "prompt", message: "Start the job runner." });
    const first = await session.nextTurn("the parent's first model request");
    first.reply([
      call("task", {
        i: "Starting job runner",
        context: "This task has its own conversation.",
        tasks: [{ name: "Runner", task: assignment, solutionSpace: "Run one background job." }],
      }),
    ]);
    const child = await session.nextTurn(
      "the runner's first model request",
      (turn) => childTurn(turn) && JSON.stringify(turn.request.body.tools ?? []).includes('"bash"')
    );
    // Oh My Pi may run the task itself as a job; the subagent's own job is the one it adds.
    const before = await admissionRequest(socket, "status");
    expect(before.turn_running).toBe(true);
    child.reply([call("bash", { i: "Starting background job", command: "sleep 30", async: true })]);
    await session.nextTurn(
      "the runner reads that its job started",
      (turn) => childTurn(turn) && conversation(turn).includes('"tool_result"')
    );
    expect(await admissionRequest(socket, "status")).toMatchObject({
      turn_running: true,
      background_jobs: before.background_jobs + 1,
    });
  }
);
