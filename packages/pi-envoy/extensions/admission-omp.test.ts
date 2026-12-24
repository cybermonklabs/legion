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

async function bootActor(
  extensions: readonly string[] = []
): Promise<{ readonly session: CardSession; readonly socket: string }> {
  const socket = join(socketScratch(), "s");
  const session = await startSession({
    answerNonToolCalls: true,
    env: { AGENT_ADMISSION_SOCKET: socket },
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
    await session.until("the mailbox to attach", async () =>
      (await admissionRequest(socket, "status")).mailbox_attached ? true : undefined
    );
    expect(await admissionRequest(socket, "close")).toEqual({
      turn_running: false,
      background_jobs: 0,
      earliest_wakeup: null,
      mailbox_attached: true,
    });
    const card = await session.card("held");
    await span(
      HOLD_WINDOW_MS,
      "no event marks a card as held, and on this host the control build that ignores close " +
        "hands the card over and its turn reaches the stand-in inside this span"
    );
    expect(session.turns).toHaveLength(0);
    expect((await admissionRequest(socket, "status")).turn_running).toBe(false);

    await admissionRequest(socket, "open");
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
    await writeFile(
      timer,
      `export default function (pi) {
  pi.on("session_start", async (_event, ctx) => {
    const before = Date.now();
    ctx.setTimeout(() => {}, 600000);
    await Bun.write(${JSON.stringify(armed)}, JSON.stringify({ before, after: Date.now() }));
  });
}
`
    );
    const { session, socket } = await bootActor([timer]);
    await session.settled();
    await session.until("the timer extension to arm", async () =>
      (await Bun.file(armed).exists()) ? true : undefined
    );
    const { before, after } = ArmedSchema.parse(JSON.parse(await readFile(armed, "utf8")));
    await session.until("the mailbox to attach", async () =>
      (await admissionRequest(socket, "status")).mailbox_attached ? true : undefined
    );
    const wake = (await admissionRequest(socket, "status")).earliest_wakeup;
    expect(wake).toBeGreaterThanOrEqual(before + 600_000);
    expect(wake).toBeLessThanOrEqual(after + 600_000);
    expect((await admissionRequest(socket, "close")).earliest_wakeup).toBe(wake);
    await admissionRequest(socket, "open");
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
