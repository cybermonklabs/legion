import { expect, test } from "bun:test";
import { readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { newestMessage, ompRoot, writeStandinProfile } from "@legion/pi-shared/test/omp-harness";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import {
  ASK_ID,
  at,
  binary,
  createStaleAskFixture,
  DISPATCH_TOKEN,
  HOUR,
  isReminder,
  OPENED_MS,
  QUESTION,
  reminderOf,
  skipped,
  stamps,
  T,
} from "../test/stale-asks-omp-fixture";

const { cleanup, staleSession, standIn } = createStaleAskFixture();

const makeDirectory = temporaryDirectories("stale-asks-omp");

// If this test fails because it is brittle, delete it.
test.skipIf(skipped)(
  "(b) the run-end self-check lists each open ask with its formatted age",
  async () => {
    const session = await staleSession(binary(), { nudge: true });
    session.state.asOf = new Date(OPENED_MS + (2 * HOUR + 15 * 60) * 1000).toISOString();
    await session.prompt("First question.");
    const check = await until("the run-end self-check side turn", () => session.selfChecks[0]);
    await session.end();

    const step = session.stepOf(1);
    expect(step.turns.map(isReminder)).toEqual([false]);
    expect(newestMessage(check.body)).toContain(`- 2h 15m · ${QUESTION}`);
  }
);

// If this test fails because it is brittle, delete it.
test.skipIf(skipped)(
  "(c) a mandatory stop (successful yield), whose reply ends on a tool call, makes no stop read and does not stamp cooldown",
  async () => {
    const yieldTool = `import { appendFileSync } from "node:fs";
export default function yieldTool(pi) {
  pi.registerTool({
    name: "yield",
    label: "yield",
    description: "End the run with a terminal yield",
    parameters: pi.zod.object({}),
    execute: async () => ({ content: [{ type: "text", text: "Yielded." }] }),
  });
  pi.on("session_stop", () => {
    appendFileSync(process.env.STALE_ASKS_STOP_PASSES, "pass\\n");
  });
}
`;
    const stopPasses = path.join(makeDirectory("passes"), "stop-passes");
    await writeFile(stopPasses, "");
    const session = await staleSession(binary(), {
      extension: yieldTool,
      env: { STALE_ASKS_STOP_PASSES: stopPasses },
      reply: (step, turn) =>
        step === 1 && turn === 0 ? [{ type: "tool_use", name: "yield", input: {} }] : undefined,
    });
    const id = String((await session.command({ type: "get_state" })).sessionId);
    session.state.asOf = T;

    await session.prompt("Yield now.");
    await until("the turn-start read to reach the stand-in", () => session.stepOf(1).start[0]);
    const yielded = session.stepOf(1);
    const passesOfYield = await until("the stop pass of the yield", () =>
      readFile(stopPasses, "utf8")
    );
    expect(passesOfYield).toBe("pass\n");
    expect(yielded.start).toHaveLength(1);
    expect(yielded.stop).toEqual([]);
    expect(yielded.turns.map(isReminder)).toEqual([false]);
    expect(await stamps(session.sessions)).toEqual([]);

    await session.prompt("Settle now.");
    const settledStep = session.stepOf(2);
    expect(settledStep.stop).toHaveLength(1);
    expect(reminderOf(settledStep.turns)).toContain(`1d 1h · question`);
    expect((await readFile(stopPasses, "utf8")).length).toBeGreaterThan(passesOfYield.length);

    await session.end();
    expect((await stamps(session.sessions)).map(({ data }) => data)).toEqual([
      { session_id: id, prompted: { [ASK_ID]: T } },
    ]);
  }
);

test.skipIf(skipped)(
  "(f) a session that answered ready_for_update makes no stop read or continuation until its next run",
  async () => {
    const updateAnsweredModule = path.resolve(
      import.meta.dir,
      "../../pi-shared/src/update-answered.ts"
    );
    const marker = `import { markUpdateAnswered } from ${JSON.stringify(updateAnsweredModule)};
export default function updateMarker(pi) {
  pi.registerTool({
    name: "mark_update",
    label: "mark_update",
    description: "Record that this session answered ready_for_update",
    parameters: pi.zod.object({}),
    execute: async (_id, _params, _signal, _onUpdate, context) => {
      markUpdateAnswered(context.sessionManager.getSessionId());
      return { content: [{ type: "text", text: "Marked." }] };
    },
  });
}
`;
    const session = await staleSession(binary(), {
      extension: marker,
      reply: (step, turn) =>
        step === 1 && turn === 0
          ? [{ type: "tool_use", name: "mark_update", input: {} }]
          : undefined,
    });
    session.state.asOf = T;

    await session.prompt("Ready for update.");
    const marked = session.stepOf(1);
    expect(marked.turns.map(isReminder)).toEqual([false, false]);
    expect(marked.stop).toEqual([]);

    await session.prompt("Next turn.");
    const next = session.stepOf(2);
    expect(next.stop).toHaveLength(1);
    expect(reminderOf(next.turns)).toContain("1d 1h · question");

    await session.end();
  }
);

// If this test fails because it is brittle, delete it.
test.skipIf(skipped)(
  "(g) a turn-start read that hangs or gets a 503 holds no turn end, a stop read that does is cut at its deadline, and neither touches the ledger",
  async () => {
    const session = await staleSession(binary());
    const id = String((await session.command({ type: "get_state" })).sessionId);

    session.state.asOf = T;
    await session.prompt("First question.");
    expect(reminderOf(session.stepOf(1).turns)).toContain("1d 1h · question");

    session.state.asOf = at(24 * HOUR);
    session.state.startAnswer = "hold";
    await session.prompt("Second question.");
    const hung = session.stepOf(2);
    expect(hung.turns.map(isReminder)).toEqual([false]);
    expect(hung.start.filter((read) => read.aborted)).toEqual([]);
    const heldStart = await until(
      "the held turn-start read to reach the stand-in",
      () => session.stepOf(2).start[0]
    );
    await until("the held turn-start read to reach its deadline", () => heldStart.aborted);
    expect(session.stepOf(2).reads).toEqual([heldStart]);

    session.state.startAnswer = "unavailable";
    await session.prompt("Third question.");
    const refused = session.stepOf(3);
    expect(refused.turns.map(isReminder)).toEqual([false]);
    expect(refused.start).toHaveLength(1);
    expect(refused.stop).toEqual([]);

    session.state.startAnswer = "snapshot";
    session.state.stopAnswer = "hold";
    await session.prompt("Fourth question.");
    const stopHung = session.stepOf(4);
    expect(stopHung.turns.map(isReminder)).toEqual([false]);
    expect(stopHung.stop).toHaveLength(1);
    await until("the held stop read to reach its deadline", () => stopHung.stop[0]?.aborted);

    session.state.stopAnswer = "unavailable";
    await session.prompt("Fifth question.");
    const stopRefused = session.stepOf(5);
    expect(stopRefused.turns.map(isReminder)).toEqual([false]);
    expect(stopRefused.stop).toHaveLength(1);

    session.state.stopAnswer = "snapshot";
    await session.prompt("Sixth question.");
    expect(reminderOf(session.stepOf(6).turns)).toContain("2d 1h · question");

    await session.end();
    expect((await stamps(session.sessions)).map(({ data }) => data)).toEqual([
      { session_id: id, prompted: { [ASK_ID]: T } },
      { session_id: id, prompted: { [ASK_ID]: at(24 * HOUR) } },
    ]);
  }
);

test.skipIf(skipped)(
  "(k) an ask answered while the turn runs, which the turn-start read still listed, gives no reminder",
  async () => {
    const session = await staleSession(binary());
    session.state.asOf = T;
    session.state.stopAnswer = "answered";
    await session.prompt("First question.");
    await session.end();

    const step = session.stepOf(1);
    expect(step.start).toHaveLength(1);
    expect(step.stop).toHaveLength(1);
    expect(step.turns.map(isReminder)).toEqual([false]);
    expect(await stamps(session.sessions)).toEqual([]);
  }
);

test.skipIf(skipped)(
  "(h) ENVOY_STALE_ASK_HOURS=0 makes no open-asks read and never continues",
  async () => {
    const session = await staleSession(binary(), { env: { ENVOY_STALE_ASK_HOURS: "0" } });
    session.state.asOf = T;
    await session.prompt("First question.");
    await session.end();

    const step = session.stepOf(1);
    expect(step.turns.map(isReminder)).toEqual([false]);
    expect(step.reads).toEqual([]);
    expect(await stamps(session.sessions)).toEqual([]);
  }
);

test.skipIf(skipped)(
  "(i) a run with no UI (`omp -p`) makes no open-asks read and never continues",
  async () => {
    const { home, workspace, sessions } = await ompRoot(binary(), "stale-asks-print-", cleanup);
    const stand = standIn(workspace, {});
    stand.state.asOf = T;
    stand.state.step = 1;
    await writeStandinProfile(home, stand.base);
    const child = Bun.spawn(
      [
        binary(),
        "-p",
        "First question.",
        "--no-extensions",
        "-e",
        path.join(import.meta.dir, "envoy.ts"),
        "--no-skills",
        "--no-rules",
        "--no-lsp",
        "--no-title",
        "--session-dir",
        sessions,
        "--cwd",
        workspace,
      ],
      {
        cwd: workspace,
        env: {
          ...bunCacheOff,
          HOME: home,
          PATH: "/usr/local/bin:/usr/bin:/bin",
          TOKIO_WORKER_THREADS: "4",
          RAYON_NUM_THREADS: "4",
          PI_WALK_WORKERS: "4",
          UV_THREADPOOL_SIZE: "4",
          ENVOY_URL: stand.base,
          DISPATCH_URL: stand.base,
          DISPATCH_TOKEN,
        },
        stdin: "ignore",
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    cleanup.push(async () => {
      child.kill("SIGKILL");
      await child.exited;
    });
    const [exit, stderr] = await settled(
      "omp -p to exit",
      Promise.all([child.exited, new Response(child.stderr).text()])
    );
    expect({ exit, stderr }).toMatchObject({ exit: 0 });
    expect(stand.reads).toEqual([]);
    expect(stand.turns.map(isReminder)).toEqual([false]);
  }
);
