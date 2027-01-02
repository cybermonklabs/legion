import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import { controllerToken, LISTENER_CALL_ATTEMPTS, ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { LAUNCHER_SOCKET_VARIABLE } from "@legion/contracts/launcher";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import {
  deleteRelayCapturingStreams,
  natsConnection,
  newestMessage,
  ompNatsGuard,
  type RelayConnection,
  relayFirstAnswers,
  sendRelayFrame,
} from "@legion/pi-shared/test/omp-harness";
import { restartRowGuard, useRowGuard } from "@legion/test-fixtures/deadline";
import { hostGate } from "@legion/test-fixtures/host-gate";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { settled, span } from "@legion/test-fixtures/wait";
import { type JetStreamManager, jetstreamManager } from "@nats-io/jetstream";
import { type Msg, headers as natsHeaders } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import {
  BUSY_FIRST_DELAY_MS,
  COLD_PANE_GUARD_MS,
  CONTROLLER_ARGS,
  type ControllerSession,
  conversation,
  createControllerFixture,
  isSettledOn,
  MessageEntrySchema,
  newHold,
  PROJECT,
  START_COMMAND,
  settledOn,
  submit,
  ToolListSchema,
  WAKE_ONE,
} from "../test/controller-start-omp-support";
import { hasJetStream } from "../test/nats-jetstream";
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

const ALONE_SEND_MS = 3_000;
const RELAY_ROW_GUARD_MS = ALONE_SEND_MS * 4 + 60_000;
test.skipIf(natsUrl === undefined && !onActions)(
  "a relay frame is answered by the session that takes it, and refused by its own cause when none does",
  async () => {
    useRowGuard(RELAY_ROW_GUARD_MS);
    const connection = await natsConnection(connect, natsUrl ?? "", "the relay frames");
    cleanup.push(() => connection.close());
    await deleteRelayCapturingStreams(connection);
    const encoder = new TextEncoder();
    const subject = `${ROLE_TOPIC_PREFIX}${controllerToken(PROJECT)}`;
    const send = (sid: string) =>
      sendRelayFrame({
        connection,
        newHeaders: natsHeaders,
        sessionID: sid,
        subject,
        payload: encoder.encode(JSON.stringify({ event_id: `evt-${randomUUID()}` })),
        seq: 1,
        storedAt: new Date().toISOString(),
        delivered: 1,
      });
    const sentAlone = async (sid: string): Promise<string[]> => {
      const driver = Bun.spawn(
        [
          process.execPath,
          "-e",
          `import { sendRelayFrame } from "@legion/pi-shared/test/omp-harness";
import { timeLeft } from "@legion/test-fixtures/wait";
import { headers } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
const connection = await connect({ servers: ${JSON.stringify(natsUrl)} });
const send = (bound) =>
  sendRelayFrame({
    connection,
    newHeaders: headers,
    sessionID: ${JSON.stringify(sid)},
    subject: ${JSON.stringify(subject)},
    payload: new TextEncoder().encode(JSON.stringify({ event_id: "evt-alone" })),
    seq: 1,
    storedAt: new Date().toISOString(),
    delivered: 1,
    ...bound,
  }).then(String, String).then((outcome) => outcome.replaceAll("\\n", " "));
process.env.LEGION_PROOF_DEADLINE_MS = String(Date.now() + ${ALONE_SEND_MS});
console.log(await send({}));
process.env.LEGION_PROOF_DEADLINE_MS = String(Date.now() + ${ALONE_SEND_MS});
console.log(await send({ withinMs: Math.floor(timeLeft()) }));
await connection.close();`,
        ],
        {
          cwd: import.meta.dir,
          env: { ...process.env },
          stdout: "pipe",
        }
      );
      const [printed] = await settled(
        `the sends to ${sid} from a process of its own`,
        Promise.all([new Response(driver.stdout).text(), driver.exited])
      );
      return printed.trim().split("\n");
    };

    const listens = async (sid: string, answer: (frame: Msg) => void): Promise<void> => {
      const session = await natsConnection(connect, natsUrl ?? "", `the session ${sid}`);
      cleanup.push(() => session.close());
      const frames = session.subscribe(deliverSubject(sid));
      void (async () => {
        for await (const message of frames) {
          if (message.headers?.get(RelayHeader.probe) === "1") {
            if (message.reply) message.respond("done");
            continue;
          }
          answer(message);
        }
      })();
      await session.flush();
    };
    const answers = (sid: string, word: string): Promise<void> =>
      listens(sid, (frame) => frame.respond(word));

    const heard = `heard-${randomUUID()}`;
    await answers(heard, "received");
    expect(await send(heard)).toBe("received");

    for (const [word, { takes, means }] of Object.entries(relayFirstAnswers)) {
      if (takes) continue;
      const sid = `refusing-${randomUUID()}`;
      await answers(sid, word);
      await expect(send(sid)).rejects.toThrow(
        `${sid} answered ${JSON.stringify(word)} on ${ROLE_TOPIC_PREFIX}${controllerToken(PROJECT)}: ${means}, so it took no frame`
      );
    }
    const babbling = `babbling-${randomUUID()}`;
    await answers(babbling, "sure thing");
    await expect(send(babbling)).rejects.toThrow(
      `${babbling} answered "sure thing" on ${ROLE_TOPIC_PREFIX}${controllerToken(PROJECT)}: a word the relay protocol does not hold, so it took no frame`
    );

    const unheard = `nobody-${randomUUID()}`;
    const sid = `silent-no-responders-${randomUUID()}`;
    await listens(sid, () => undefined);
    const [[unheardOutcome, unheardBounded], [silentOutcome, silentBounded]] = await Promise.all([
      sentAlone(unheard),
      sentAlone(sid),
    ]);

    expect(unheardOutcome).toMatch(
      new RegExp(`${unheard} took no relay frame on \\S+: .*no responders`)
    );
    expect(unheardBounded).toMatch(
      new RegExp(`${unheard} took no relay frame .* within \\d+ ms: .*no responders`)
    );

    expect(silentOutcome).toMatch(
      new RegExp(`${sid} took no relay frame on \\S+: .*still unanswered`)
    );
    const noRespondersCause = /took no relay frame on \S+(?: within \d+ ms)?: .*no responders/i;
    expect(silentOutcome).not.toMatch(noRespondersCause);
    expect(silentBounded).toMatch(
      new RegExp(`${sid} took no relay frame .* within \\d+ ms: .*TimeoutError: timeout`)
    );
    expect(silentBounded).not.toMatch(noRespondersCause);
  },
  RELAY_ROW_GUARD_MS
);

const jetStreamUrl =
  process.env.LEGION_TEST_NATS_URLS?.split(",")[0] ||
  (natsUrl !== undefined && (await hasJetStream(natsUrl)) ? natsUrl : undefined);

const jetStream = hostGate({
  reason:
    jetStreamUrl === undefined
      ? "No NATS server with JetStream: LEGION_TEST_NATS_URLS names none, and LEGION_TEST_NATS_URL names none or one without JetStream."
      : "",
});

function ownRelayStream(
  manager: JetStreamManager,
  label: string
): { readonly name: string; readonly subjects: string[] } {
  const id = randomUUID();
  const stream = { name: `${label}_${id}`, subjects: [deliverSubject(`${label}-${id}`)] };
  cleanup.push(() => deleteIfThere(manager, stream.name));
  return stream;
}

async function deleteIfThere(manager: JetStreamManager, name: string): Promise<void> {
  await manager.streams.delete(name).catch((error: unknown) => {
    if (!(error instanceof Error && error.message.includes("stream not found"))) throw error;
  });
}

const OWN_STREAM_TRIES = 5;
const OWN_STREAM_ROW_GUARD_MS = 5_000;

jetStream.describe("JetStream relay streams", () => {
  test("two cases that delete the same stream on the relay subjects at once both go on, and none is left", async () => {
    useRowGuard(OWN_STREAM_ROW_GUARD_MS);
    const connection = await natsConnection(connect, jetStreamUrl ?? "", "the relay streams");
    cleanup.push(() => connection.close());
    const manager = await jetstreamManager(connection);
    const stream = ownRelayStream(manager, "TWO_CALLS");
    for (let attempt = 1; ; attempt += 1) {
      await deleteRelayCapturingStreams(connection);
      await manager.streams.add(stream);
      const listed = Promise.withResolvers<void>();
      let lists = 0;
      const deletes: string[] = [];
      const holding = (): RelayConnection => {
        let first = true;
        return {
          async request(subject, payload, options) {
            let reply: { readonly data: Uint8Array };
            try {
              reply = await connection.request(subject, payload, {
                timeout: options?.timeout ?? 5_000,
              });
            } catch (error) {
              listed.resolve();
              throw error;
            }
            if (subject === "$JS.API.STREAM.NAMES" && first) {
              first = false;
              lists += 1;
              if (lists === 2) listed.resolve();
              await listed.promise;
            }
            if (subject === `$JS.API.STREAM.DELETE.${stream.name}`) {
              deletes.push(new TextDecoder().decode(reply.data));
            }
            return reply;
          },
        };
      };
      const both = await Promise.all([
        deleteRelayCapturingStreams(holding()),
        deleteRelayCapturingStreams(holding()),
      ]);
      const taken = deletes.filter((answer) => answer.includes('"success":true')).length;
      const gone = deletes.filter((answer) => answer.includes('"err_code":10059')).length;
      if (taken === 1 && gone === 1) {
        expect(both.map((found) => found.includes(stream.name))).toEqual([true, true]);
        break;
      }
      if (attempt === OWN_STREAM_TRIES) {
        throw new Error(
          `in ${OWN_STREAM_TRIES} tries the two calls' deletes of ${stream.name} were never answered one taken and one "stream not found" (last: ${JSON.stringify(deletes)}), so the interleaving this case is for never happened`
        );
      }
    }
    const left: string[] = [];
    for await (const name of manager.streams.names(stream.subjects[0])) left.push(name);
    expect(left).toEqual([]);
  }, 5_000);

  test("a stream on the relay subjects made again after its delete fails the call, naming it", async () => {
    useRowGuard(OWN_STREAM_ROW_GUARD_MS);
    const connection = await natsConnection(connect, jetStreamUrl ?? "", "the relay streams");
    cleanup.push(() => connection.close());
    const manager = await jetstreamManager(connection);
    const stream = ownRelayStream(manager, "REMADE");
    for (let attempt = 1; ; attempt += 1) {
      await deleteRelayCapturingStreams(connection);
      await manager.streams.add(stream);
      let remade = false;
      const remaking: RelayConnection = {
        async request(subject, payload, options) {
          const reply = await connection.request(subject, payload, {
            timeout: options?.timeout ?? 5_000,
          });
          if (subject === `$JS.API.STREAM.DELETE.${stream.name}` && !remade) {
            remade = true;
            await manager.streams.add(stream);
          }
          return reply;
        },
      };
      const outcome = await deleteRelayCapturingStreams(remaking).then(
        (found) => `went on, having found ${JSON.stringify(found)}`,
        (error: unknown) => String(error)
      );
      if (
        /the NATS server still holds streams that capture a relay subject: /.test(outcome) &&
        outcome.includes(stream.name)
      ) {
        break;
      }
      if (attempt === OWN_STREAM_TRIES) {
        throw new Error(
          `in ${OWN_STREAM_TRIES} tries the call never failed on ${stream.name} made again after its delete${remade ? "" : " (the last try never deleted it)"}: ${outcome}`
        );
      }
    }
  }, 5_000);
});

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
    await span(3_000, "observe the refused claim without sending any input");
    expect(session.turns).toHaveLength(0);
    const typed = `TYPED-${randomUUID().slice(0, 8)}`;
    session.terminal.write(typed);
    await session.shows("the typed text in the composer", typed);
    session.terminal.write("\r");
    const first = await session.nextTurn("the first model request after the refusal");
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

async function firstBusyWait(session: ControllerSession): Promise<number> {
  const shown = await session.until(
    "a wait of the busy claim on screen",
    () =>
      /was answered 503 at attempt 1; claiming it again in (\d+) ms/.exec(
        session.terminal.screen()
      )?.[1]
  );
  return Number(shown);
}

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "the terminal shows a claim that exhausts its retries, and the operator can claim again",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let busy = true;
    const landed = Promise.withResolvers<void>();
    let didLand = false;
    const session = await startController(
      {
        roleSetBusy: () => busy,
        onRoleClaim: () => {
          didLand = true;
          landed.resolve();
        },
      },
      CONTROLLER_ARGS,
      { roleClaimRetryFirstDelayMs: BUSY_FIRST_DELAY_MS }
    );
    expect(await firstBusyWait(session)).toBe(BUSY_FIRST_DELAY_MS);
    await session.shows(
      "the busy claim's failure on screen",
      "the controller claim failed",
      "/legion-claim-controller"
    );
    expect(didLand).toBe(false);
    expect(session.turns).toHaveLength(0);

    busy = false;
    await submit(session, START_COMMAND);
    await settled("the role claim after /legion-controller-start is retried", landed.promise);
    expect(session.turns).toHaveLength(0);
  }
);

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "control: a person's controller claim the listener answers 503 once and then takes claims the role",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let claims = 0;
    const landed = Promise.withResolvers<void>();
    const session = await startController(
      {
        roleSetBusy: () => ++claims <= LISTENER_CALL_ATTEMPTS,
        onRoleClaim: () => landed.resolve(),
      },
      CONTROLLER_ARGS,
      { roleClaimRetryFirstDelayMs: BUSY_FIRST_DELAY_MS }
    );
    expect(await firstBusyWait(session)).toBe(BUSY_FIRST_DELAY_MS);
    await settled("the role claim the listener takes after its 503s", landed.promise);
    expect(claims).toBe(LISTENER_CALL_ATTEMPTS + 1);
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
      waitForInputReady: true,
      register: () => {
        registrations += 1;
        return registrations === 1
          ? Response.json(fixture)
          : Response.json({ error: "capability revoked" }, { status: 403 });
      },
    });
    const baseline = `FIRST-${randomUUID().slice(0, 8)}`;
    await submit(session, baseline);
    const initial = await session.nextTurn("the operator's first model request");
    expect(newestMessage(initial.request.body)).toContain(baseline);
    initial.reply("First input answered.");
    await settledOn(session, "First input answered.");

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
  "a /new during the start claim claims the new session and nothing for the old one",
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
    const claims: unknown[] = [];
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
      listener: (url, body) => {
        if (url.pathname === "/v1/roles/set") claims.push(body.session_id);
        return undefined;
      },
    });
    cleanup.push(async () => held.resolve());
    const first = await session.until("the start claim's registration", () => registrations[0]);
    firstSession = String(first.sessionId);

    session.terminal.write("/new");
    await session.shows("/new in the composer", "/new");
    session.terminal.write("\r");
    const switched = await session.until("the new session's listener request", () => newSession);
    held.resolve();

    const reclaimed = await session.until("the re-claim's registration", () => registrations[1]);
    expect(reclaimed.sessionId).toBe(switched);
    await session.until("the new session's role claim", () =>
      claims.includes(switched) ? true : undefined
    );
    expect(claims).toEqual([switched]);
    expect(session.turns).toHaveLength(0);

    const typed = `NEW-INPUT-${randomUUID().slice(0, 8)}`;
    await submit(session, typed);
    const firstTurn = await session.nextTurn("the new session's first model request");
    expect(newestMessage(firstTurn.request.body)).toContain(typed);
    firstTurn.reply("New input answered.");
    await session.shows("the new session's reply", "New input answered.");
    const [replacedUsers, newUsers] = await Promise.all(
      [first.ompSessionFile, reclaimed.ompSessionFile].map(async (file) =>
        completeLines(await readFile(String(file), "utf8")).flatMap((line) => {
          const entry = MessageEntrySchema.safeParse(JSON.parse(line));
          return entry.success && entry.data.message.role === "user"
            ? [JSON.stringify(entry.data)]
            : [];
        })
      )
    );
    expect(replacedUsers).toEqual([]);
    expect(newUsers).toHaveLength(1);
    expect(newUsers?.[0]).toContain(typed);
    expect(session.turns).toHaveLength(1);
  }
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
      waitForInputReady: true,
      register: () => {
        registrations += 1;
        return registrations === 1
          ? Response.json(fixture)
          : Response.json({ error: "capability revoked" }, { status: 403 });
      },
      keybindings: "app.session.new: alt+n\n",
    });
    const input = `FIRST-${randomUUID().slice(0, 8)}`;
    await submit(session, input);
    const first = await session.nextTurn("the operator's first model request");
    expect(newestMessage(first.request.body)).toContain(input);
    expect(JSON.stringify(first.request.body.system)).toContain(CONTROLLER_ARGS[1]);
    first.replyBlocks([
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
      const turn = await session.nextTurn("the operator turn's request after the task call");
      if (conversation(turn.request).includes(input)) {
        turn.reply("The task is running.");
        break;
      }
    }
    await session.shows("the operator turn's reply", "The task is running.");
    await session.until("the subagent's own first model request", () =>
      session.turns.some((turn) => {
        const messages = JSON.stringify(turn.request.body.messages ?? []);
        const system = JSON.stringify(turn.request.body.system ?? null);
        const tools = turn.request.body.tools;
        return (
          messages.includes("Reply with done.") &&
          Array.isArray(tools) &&
          tools.length > 0 &&
          !messages.includes(input) &&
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
  "the daemon-launched controller reports ready and stays idle until input",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const ready = newHold();
    const session = await startDaemonController({ ready });
    await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
    expect(session.turns).toHaveLength(0);
    ready.release();
    await span(3_000, "observe the ready controller without sending any input");
    expect((await session.state()).isSettled).toBe(true);
    expect(session.turns).toHaveLength(0);

    const input = `OPERATOR-${randomUUID().slice(0, 8)}`;
    session.deliver(input);
    const first = await session.nextTurn("the operator's first RPC input");
    expect(newestMessage(first.request.body)).toContain(input);
    first.reply("Operator input answered.");
    await session.until("the operator's turn to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );
    expect(session.turns).toHaveLength(1);
  }
);

test.skipIf(skip)(
  "a startup card starts the daemon-launched controller's first turn once ready is released",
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
    const card = inbound.storeCard(claimed, "daemon-startup");
    await card.deliver(claimed);
    await card.deliver(claimed, 2);
    expect((await session.state()).isStreaming).toBe(false);
    expect(session.turns).toHaveLength(0);
    ready.release();

    const wake = await session.nextTurn("the startup card's first model request");
    const offered = ToolListSchema.parse(wake.request.body).tools.map(({ name }) => name);
    expect(offered).not.toContain("ask");
    expect(offered).toContain("legion");
    const first = conversation(wake.request);
    const cardAt = first.indexOf(card.summary);
    expect(cardAt).toBeGreaterThanOrEqual(0);
    expect(first.indexOf(WAKE_ONE)).toBeGreaterThan(cardAt);
    wake.reply("Read the startup card.");
    await session.until("the session to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );
    expect(session.turns).toHaveLength(1);
    const delivered = (await session.transcriptLines()).filter(
      (line) => line.includes('"custom_message"') && line.includes(card.summary)
    );
    expect(delivered).toHaveLength(1);
  }
);

const WAKE_BY_MS = 10_000;

test.skipIf(skip)(
  "beside the launcher, a card that reaches the daemon-launched controller while its claim runs starts its first turn once the claim is done, with no legion tool",
  async () => {
    useRowGuard(PANE_ROW_GUARD_MS);
    const ready = newHold();
    let sid: string | undefined;
    const session = await startDaemonController(
      {
        ready,
        onRoleClaim: (claimed) => {
          sid = claimed;
        },
      },
      {
        environment: async () => ({
          [LAUNCHER_SOCKET_VARIABLE]: "/run/legion-launcher/agent.sock",
        }),
      }
    );
    cleanup.push(async () => ready.release());
    await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
    const claimed = await session.until("the controller role's claim", () => sid);
    const inbound = await controllerInbound(setup().nats);
    const card = inbound.storeCard(claimed, "while-claiming");
    await card.deliver(claimed);
    expect(session.turns).toHaveLength(0);
    const released = Date.now();
    ready.release();

    const wake = await session.nextTurn("the model request of the card's wake");
    expect(Date.now() - released).toBeLessThan(WAKE_BY_MS);
    const offered = ToolListSchema.parse(wake.request.body).tools.map(({ name }) => name);
    expect(offered).not.toContain("legion");
    const first = conversation(wake.request);
    expect(first).toContain(card.summary);
    expect(first).toContain(WAKE_ONE);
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
    const input = `OPERATOR-${randomUUID().slice(0, 8)}`;
    session.deliver(input);
    const first = await session.nextTurn("the controller's first model request");
    expect(newestMessage(first.request.body)).toContain(input);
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
