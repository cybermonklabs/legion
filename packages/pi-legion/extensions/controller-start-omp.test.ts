import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import { LAUNCHER_SOCKET_VARIABLE } from "@legion/contracts/launcher";
import { CONTROLLER_START_TAG } from "@legion/pi-shared/startup-turn";
import { newestMessage, ompNatsGuard, ownMessages } from "@legion/pi-shared/test/omp-harness";
import { restartRowGuard, useRowGuard } from "@legion/test-fixtures/deadline";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { settled, span } from "@legion/test-fixtures/wait";
import {
  COLD_PANE_GUARD_MS,
  CONTROLLER_ARGS,
  conversation,
  createControllerFixture,
  isSettledOn,
  MessageEntrySchema,
  newHold,
  START_COMMAND,
  START_MESSAGE,
  START_MESSAGE_JSON,
  settledOn,
  ToolListSchema,
  WAKE_ONE,
  WAKE_TEXT,
} from "../test/controller-start-omp-support";
import { PANE_ROW_GUARD_MS } from "../test/phase-stall-pane";

const { skip, setup, onActions } = ompNatsGuard();
const natsUrl = process.env.LEGION_TEST_NATS_URL;
const { cleanup, controllerInbound, startController, startDaemonController } =
  createControllerFixture();
afterEach(async () => {
  useRowGuard(COLD_PANE_GUARD_MS);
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
}, COLD_PANE_GUARD_MS);

test.skipIf(skip)(
  "the start message starts the first turn, once",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const session = await startController();
    const start = await session.nextTurn("the start turn's model request");
    const prompt = ownMessages(start.request.body).find((message) =>
      JSON.stringify(message).includes(START_MESSAGE_JSON)
    );
    expect(prompt).toMatchObject({ role: "user" });
    expect(conversation(start.request)).not.toContain(CONTROLLER_START_TAG);
    expect(ToolListSchema.parse(start.request.body).tools.map(({ name }) => name)).toContain("ask");
    start.reply("Start procedure done.");
    await settledOn(session, "Start procedure done.");

    for (const turn of session.turns) {
      expect(JSON.stringify(turn.request.body)).not.toContain(START_COMMAND);
    }
    await session.transcriptWhole();
    const lines = await session.transcriptLines();
    expect(lines.filter((line) => line.includes(START_COMMAND))).toEqual([]);
    const entries = (await session.messages()).filter(({ message }) => message.role === "user");
    expect(entries[0]?.message.tag).toBe(CONTROLLER_START_TAG);
    const userMessages = entries.map((entry) => JSON.stringify(entry));
    expect(userMessages[0]).toContain(START_MESSAGE_JSON);
    expect(userMessages.filter((entry) => entry.includes(START_MESSAGE_JSON))).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "the operator sees a claim refusal",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const session = await startController({
      register: () => Response.json({ error: "invalid controller capability" }, { status: 403 }),
    });
    await session.shows(
      "the claim refusal's warning on screen",
      "the controller claim failed",
      "invalid controller capability",
      "/legion-claim-controller"
    );
    await span(
      3_000,
      "a start message the refused claim does not send leaves no state to read, and no later action marks a moment it would have come by: only a quiet window with no Messages request shows the absence"
    );
    expect(session.turns).toHaveLength(0);
    const typed = `TYPED-${randomUUID().slice(0, 8)}`;
    session.terminal.write(typed);
    await session.shows("the typed text in the composer", typed);
    session.terminal.write("\r");
    const first = await session.nextTurn("the first model request after the refusal");
    expect(conversation(first.request)).not.toContain(START_MESSAGE_JSON);
    expect(newestMessage(first.request.body)).toContain(typed);
    first.reply("Typed message answered.");
    await session.until("the typed text's turn to settle", async () => {
      const extra = session.turns[1];
      if (extra !== undefined) {
        throw new Error(
          `a model request came after the typed text's, on ${newestMessage(extra.request.body)}`
        );
      }
      return (await isSettledOn(session, "Typed message answered.")) ? true : undefined;
    });
    expect(session.turns).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "the operator sees a refused re-claim after /new",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const fixture: unknown = JSON.parse(
      await readFile(
        path.resolve(
          import.meta.dir,
          "../../contracts/fixtures/daemon-api/register-controller.json"
        ),
        "utf8"
      )
    );
    let registrations = 0;
    const session = await startController({
      register: () => {
        registrations += 1;
        return registrations === 1
          ? Response.json(fixture)
          : Response.json({ error: "capability revoked" }, { status: 403 });
      },
    });
    const start = await session.nextTurn("the start turn's model request");
    start.reply("Start procedure done.");
    await settledOn(session, "Start procedure done.");

    session.terminal.write("/new");
    await session.shows("/new in the composer", "/new");
    session.terminal.write("\r");
    await session.until("the re-claim's registration", () =>
      registrations >= 2 ? true : undefined
    );
    await session.shows(
      "the re-claim's refusal on screen after /new",
      "re-claiming the controller for this session failed",
      "capability revoked"
    );
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "the operator sees the hand-over notice after a /new during the start claim",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const fixture: unknown = JSON.parse(
      await readFile(
        path.resolve(
          import.meta.dir,
          "../../contracts/fixtures/daemon-api/register-controller.json"
        ),
        "utf8"
      )
    );
    const registrations: Record<string, unknown>[] = [];
    const held = Promise.withResolvers<void>();
    let firstSession: string | undefined;
    let newSession: string | undefined;
    const session = await startController({
      register: async (body) => {
        registrations.push(body);
        if (registrations.length === 1) await held.promise;
        return Response.json(fixture);
      },
      onListener: (sid) => {
        if (firstSession !== undefined && sid !== "" && sid !== firstSession) newSession ??= sid;
      },
    });
    const first = await session.until("the start claim's registration", () => registrations[0]);
    firstSession = String(first.sessionId);

    session.terminal.write("/new");
    await session.shows("/new in the composer", "/new");
    session.terminal.write("\r");
    const switched = await session.until("the new session's listener request", () => newSession);
    held.resolve();
    await session.shows(
      "the hand-over notice on screen after the /new's reset",
      "the session changed while the controller claim ran"
    );

    const start = await session.nextTurn("the start turn's model request");
    const reclaimed = await session.until("the re-claim's registration", () => registrations[1]);
    expect(reclaimed.sessionId).toBe(switched);
    expect(conversation(start.request)).toContain(START_MESSAGE_JSON);
    start.reply("Start procedure done.");
    await session.shows("the start turn's reply", "Start procedure done.");

    const [replacedUsers, newUsers] = await session.until(
      "the new session's transcript to hold the start message",
      async () => {
        const users = await Promise.all(
          [first.ompSessionFile, reclaimed.ompSessionFile].map(async (file) =>
            completeLines(await readFile(String(file), "utf8")).flatMap((line) => {
              const entry = MessageEntrySchema.safeParse(JSON.parse(line));
              return entry.success && entry.data.message.role === "user"
                ? [JSON.stringify(entry.data)]
                : [];
            })
          )
        );
        return (users[1]?.length ?? 0) > 0 ? users : undefined;
      }
    );
    expect(newUsers?.[0]).toContain(START_MESSAGE_JSON);
    expect(newUsers?.filter((entry) => entry.includes(START_MESSAGE_JSON))).toHaveLength(1);
    expect(replacedUsers).toEqual([]);
    expect(session.turns).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "the operator sees a refused re-claim after /new from a focused subagent view",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const fixture: unknown = JSON.parse(
      await readFile(
        path.resolve(
          import.meta.dir,
          "../../contracts/fixtures/daemon-api/register-controller.json"
        ),
        "utf8"
      )
    );
    let registrations = 0;
    const session = await startController({
      register: () => {
        registrations += 1;
        return registrations === 1
          ? Response.json(fixture)
          : Response.json({ error: "capability revoked" }, { status: 403 });
      },
      keybindings: "app.session.new: alt+n\n",
    });
    const start = await session.nextTurn("the start turn's model request");
    expect(JSON.stringify(start.request.body.system)).toContain(CONTROLLER_ARGS[1]);
    start.replyBlocks([
      {
        type: "tool_use",
        name: "task",
        input: {
          agent: "task",
          task: "Reply with done.",
          solutionSpace: "Nothing to explore.",
        },
      },
    ]);
    for (;;) {
      const turn = await session.nextTurn("the start turn's request after the task call");
      if (JSON.stringify(turn.request.body.messages ?? []).includes(START_MESSAGE_JSON)) {
        turn.reply("Start procedure done.");
        break;
      }
    }
    await session.shows("the start turn's reply", "Start procedure done.");
    await session.until("the subagent's own first model request", () =>
      session.turns.some((turn) => {
        const messages = JSON.stringify(turn.request.body.messages ?? []);
        const system = JSON.stringify(turn.request.body.system ?? null);
        const tools = turn.request.body.tools;
        return (
          messages.includes("Reply with done.") &&
          Array.isArray(tools) &&
          tools.length > 0 &&
          !messages.includes(START_MESSAGE_JSON) &&
          !system.includes(CONTROLLER_ARGS[1])
        );
      })
        ? true
        : undefined
    );

    const subagent = await session.until("the subagent's row in the Subagents panel", () => {
      for (const line of session.terminal.screen().split("\n")) {
        const at = line.indexOf("Reply with done.");
        if (at < 0 || !line.includes("└─")) continue;
        const name = line.slice(0, at).trim().split(/\s+/).at(-1);
        if (name !== undefined && /^[A-Za-z]/.test(name)) return name;
      }
      return undefined;
    });
    const focusedView = `👻 ${subagent}`;
    expect(session.terminal.screen()).not.toContain(focusedView);

    session.terminal.write("\x1ba");
    await session.shows("the agent hub with the running subagent", "Agent Hub", "1 running");
    session.terminal.write("\r");
    await session.shows("the subagent's view focused", focusedView, "Reply with done.");

    session.terminal.write("\x1bn");
    await session.until("the re-claim's registration", () =>
      registrations >= 2 ? true : undefined
    );
    await session.shows(
      "the re-claim's refusal on screen after /new from the focused view",
      "re-claiming the controller for this session failed",
      "capability revoked"
    );
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a peer card and a legacy daemon notice that arrive while the start turn runs each reach the operator after the start prompt",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const inbound = await controllerInbound(setup().nats);
    let sid: string | undefined;
    const session = await startController({
      onRoleClaim: (claimed) => {
        sid = claimed;
      },
      fault: inbound.fault,
    });
    const claimed = await session.until("the controller role's claim", () => sid);
    const start = await session.nextTurn("the start turn's model request");
    const { card, taken } = inbound.card(claimed, "claim");
    await taken;
    const notice = inbound.notice(claimed);
    await inbound.repeat(claimed, card);
    expect(session.turns).toHaveLength(1);
    const first = conversation(start.request);
    expect(first).toContain(START_MESSAGE_JSON);
    expect(first).not.toContain(card.summary);
    expect(first).not.toContain(notice);
    let reply = "Start procedure done.";
    start.reply(reply);

    const reached = (): boolean =>
      session.turns.some(({ request }) => conversation(request).includes(card.summary)) &&
      session.turns.some(({ request }) => conversation(request).includes(notice));
    for (let answered = 1; ; answered += 1) {
      const next = await session.until(
        "the next model request, or the session settled with the card and the notice read",
        async () => {
          if (session.turns.length > answered) return "request";
          return reached() && (await isSettledOn(session, reply)) ? "settled" : undefined;
        }
      );
      if (next === "settled") break;
      reply = `Reply ${answered + 1}.`;
      (await session.nextTurn(`model request ${answered + 1}`)).reply(reply);
    }
    for (const { request } of session.turns.slice(1)) {
      const held = conversation(request);
      const startAt = held.indexOf(START_MESSAGE_JSON);
      expect(startAt).toBeGreaterThanOrEqual(0);
      for (const text of [card.summary, notice]) {
        if (held.includes(text)) expect(held.indexOf(text)).toBeGreaterThan(startAt);
      }
    }
    expect(reached()).toBe(true);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "the daemon-launched controller's start prompt is its first turn, and a startup card's wake runs after it",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const ready = newHold();
    let sid: string | undefined;
    const session = await startDaemonController({
      ready,
      onRoleClaim: (claimed) => {
        sid = claimed;
      },
    });
    await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
    const claimed = await session.until("the controller role's claim", () => sid);
    const inbound = await controllerInbound(setup().nats);
    const { card, taken } = inbound.card(claimed, "daemon-startup");
    await taken;
    await inbound.repeat(claimed, card);
    expect(session.turns).toHaveLength(0);
    ready.release();

    await session.state();
    expect((await session.state()).isStreaming).toBe(false);
    expect(session.turns).toHaveLength(0);
    session.deliver(START_MESSAGE);

    const start = await session.nextTurn("the first model request");
    const offered = ToolListSchema.parse(start.request.body).tools.map(({ name }) => name);
    expect(offered).not.toContain("ask");
    expect(offered).toContain("legion");
    const first = conversation(start.request);
    expect(first).toContain(START_MESSAGE_JSON);
    expect(first).not.toMatch(WAKE_TEXT);
    expect(first.indexOf(card.summary)).toBeGreaterThanOrEqual(0);
    expect(first.indexOf(card.summary)).toBeLessThan(first.indexOf(START_MESSAGE_JSON));
    start.reply("Start procedure done.");

    const wake = await session.nextTurn("the startup wake's model request");
    expect(conversation(wake.request)).toContain(WAKE_ONE);
    wake.reply("Read the startup card.");
    await session.until("the session to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );
    expect(session.turns).toHaveLength(2);
  },
  COLD_PANE_GUARD_MS
);

const WAKE_BY_MS = 10_000;

test.skipIf(skip)(
  "beside the launcher, a card that reaches the daemon-launched controller while its claim runs starts its first turn once the claim is done, well before the 30 s hold, with no start prompt and no legion tool",
  async () => {
    useRowGuard(PANE_ROW_GUARD_MS);
    const subscribing = newHold();
    const inbound = await controllerInbound(setup().nats);
    let sid: string | undefined;
    const session = await startDaemonController(
      {
        onRoleClaim: (claimed) => {
          sid = claimed;
        },
        listener: async (url, body) => {
          const topics: unknown[] = Array.isArray(body.topics) ? body.topics : [];
          const subscribes = url.pathname === "/v1/interests/subscribe";
          if (subscribes && topics.includes(inbound.noticeSubject)) await subscribing.wait();
          return undefined;
        },
      },
      {
        environment: async () => ({
          [LAUNCHER_SOCKET_VARIABLE]: "/run/legion-launcher/agent.sock",
        }),
      }
    );
    cleanup.push(async () => subscribing.release());
    const claimed = await session.until("the controller role's claim", () => sid);
    await session.until("the subscription to the controller topic", () =>
      subscribing.reached() ? true : undefined
    );
    const { card, taken } = inbound.card(claimed, "while-claiming");
    await taken;
    expect(session.turns).toHaveLength(0);
    const released = Date.now();
    subscribing.release();

    const wake = await session.nextTurn("the model request of the card's wake");
    expect(Date.now() - released).toBeLessThan(WAKE_BY_MS);
    const offered = ToolListSchema.parse(wake.request.body).tools.map(({ name }) => name);
    expect(offered).not.toContain("legion");
    const first = conversation(wake.request);
    expect(first).toContain(card.summary);
    expect(first).toContain(WAKE_ONE);
    expect(first).not.toContain(START_MESSAGE_JSON);
    wake.reply("Read the card.");
    await session.until("the session to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );
    expect(session.turns).toHaveLength(1);
  },
  60_000
);

const STUCK_TURN_GUARD_MS = 25_000;

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "the daemon-launched controller continues its turn after a stuck tool reaches its deadline",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const ready = newHold();
    const session = await startDaemonController({ ready }, { stuckToolDeadlineMs: 100 });
    await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
    restartRowGuard(STUCK_TURN_GUARD_MS);
    ready.release();
    await session.state();
    session.deliver(START_MESSAGE);
    const first = await session.nextTurn("the controller's first model request");
    first.replyBlocks([{ type: "tool_use", name: "stuck_controller_tool", input: {} }]);

    const next = await session.nextTurn("a model request after the stuck call deadline");
    expect(conversation(next.request)).toContain("did not finish within its deadline of 100 ms");
    next.reply("The tool timed out. I can still handle requests.");
    await session.until("the controller to finish its turn", async () =>
      (await session.state()).isSettled ? true : undefined
    );
  },
  COLD_PANE_GUARD_MS + STUCK_TURN_GUARD_MS
);
