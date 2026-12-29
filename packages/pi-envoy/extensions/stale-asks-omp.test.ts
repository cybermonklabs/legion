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
  onActions,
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
    const session = await staleSession(binary(), { arm: true });
    session.state.asOf = new Date(OPENED_MS + (2 * HOUR + 15 * 60) * 1000).toISOString();
    await session.prompt("First question.");
    const check = await until("the run-end self-check side turn", () => session.selfChecks[0]);
    await session.end();

    const step = session.stepOf(1);
    expect(step.turns.map(isReminder)).toEqual([false]);
    expect(step.before).toHaveLength(1);
    expect(step.after).toHaveLength(1);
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
    const yielded = session.stepOf(1);
    const passes = (await readFile(stopPasses, "utf8")).split("\n").filter(Boolean).length;
    expect([0, 1]).toContain(passes);
    if (onActions) expect(passes).toBe(1);
    expect(yielded.after).toEqual([]);
    expect(yielded.turns.map(isReminder)).toEqual([false]);
    expect(await stamps(session.sessions)).toEqual([]);

    await session.prompt("Settle now.");
    const settledStep = session.stepOf(2);
    expect(settledStep.between).toHaveLength(2);
    expect(settledStep.after).toEqual([]);
    expect(reminderOf(settledStep.turns)).toContain(`1d 1h · question`);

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
    expect(marked.after).toEqual([]);

    await session.prompt("Next turn.");
    const next = session.stepOf(2);
    expect(next.between).toHaveLength(2);
    expect(next.after).toEqual([]);
    expect(reminderOf(next.turns)).toContain("1d 1h · question");

    await session.end();
  }
);

// If this test fails because it is brittle, delete it.
test.skipIf(skipped)(
  "(g) a hanging or 503 Dispatch never blocks turn end and leaves the ledger intact",
  async () => {
    const session = await staleSession(binary());
    const id = String((await session.command({ type: "get_state" })).sessionId);

    session.state.asOf = T;
    await session.prompt("First question.");
    expect(reminderOf(session.stepOf(1).turns)).toContain("1d 1h · question");

    session.state.asOf = at(HOUR);
    session.state.stopAnswer = "hold";
    await session.prompt("Second question.");
    const hung = session.stepOf(2);
    expect(hung.turns.map(isReminder)).toEqual([false]);
    expect(hung.after).toHaveLength(1);

    session.state.asOf = at(2 * HOUR);
    session.state.stopAnswer = "unavailable";
    await session.prompt("Third question.");
    const refused = session.stepOf(3);
    expect(refused.turns.map(isReminder)).toEqual([false]);
    expect(refused.after).toHaveLength(1);

    session.state.asOf = at(24 * HOUR - 1);
    session.state.stopAnswer = "snapshot";
    await session.prompt("Fourth question.");
    expect(session.stepOf(4).turns.map(isReminder)).toEqual([false]);

    session.state.asOf = at(24 * HOUR);
    await session.prompt("Fifth question.");
    expect(reminderOf(session.stepOf(5).turns)).toContain("2d 1h · question");

    session.state.stopAnswer = "hold";
    await session.prompt("Sixth question.");
    expect(
      hung.after[0]?.aborted,
      "the held read closed before a later one reached its limit"
    ).toBe(true);

    await session.end();
    expect((await stamps(session.sessions)).map(({ data }) => data)).toEqual([
      { session_id: id, prompted: { [ASK_ID]: T } },
      { session_id: id, prompted: { [ASK_ID]: at(24 * HOUR) } },
    ]);
  }
);

test.skipIf(skipped)(
  "(h) ENVOY_STALE_ASK_HOURS=0 makes no stop read and never continues",
  async () => {
    const session = await staleSession(binary(), { env: { ENVOY_STALE_ASK_HOURS: "0" } });
    session.state.asOf = T;
    await session.prompt("First question.");
    await session.end();

    const step = session.stepOf(1);
    expect(step.turns.map(isReminder)).toEqual([false]);
    expect(step.after).toEqual([]);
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
