import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import { controllerToken, LISTENER_CALL_ATTEMPTS, ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { CONTROLLER_START_TAG } from "@legion/pi-shared/startup-turn";
import {
  deleteRelayCapturingStreams,
  newestMessage,
  ompNatsGuard,
  ownMessages,
  type RelayConnection,
  type Request,
  relayFirstAnswers,
  sendRelayFrame,
} from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { restartRowGuard, useRowGuard } from "@legion/test-fixtures/deadline";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { settled, span } from "@legion/test-fixtures/wait";
import {
  connect,
  type JetStreamManager,
  type Msg,
  headers as natsHeaders,
  StringCodec,
} from "nats";
import type { z } from "zod";
import {
  BUSY,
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
  START_MESSAGE,
  START_MESSAGE_JSON,
  settledOn,
  ToolListSchema,
  WAKE_ONE,
  WAKE_TEXT,
} from "../test/controller-start-omp-support";

const { skip, setup, onActions } = ompNatsGuard();
const natsUrl = process.env.LEGION_TEST_NATS_URL;
const { cleanup, controllerInbound, startController, startDaemonController } =
  createControllerFixture();
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

const ALONE_SEND_MS = 3_000;
const RELAY_ROW_GUARD_MS = ALONE_SEND_MS * 4 + 60_000;
test.skipIf(natsUrl === undefined && !onActions)(
  "a relay frame is answered by the session that takes it, and refused by its own cause when none does",
  async () => {
    useRowGuard(RELAY_ROW_GUARD_MS);
    const connection = await connect({ servers: natsUrl ?? "" });
    cleanup.push(() => connection.close());
    await deleteRelayCapturingStreams(connection);
    const codec = StringCodec();
    const subject = `${ROLE_TOPIC_PREFIX}${controllerToken(PROJECT)}`;
    const send = (sid: string) =>
      sendRelayFrame({
        connection,
        newHeaders: natsHeaders,
        sessionID: sid,
        subject,
        payload: codec.encode(JSON.stringify({ event_id: `evt-${randomUUID()}` })),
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
import { connect, headers, StringCodec } from "nats";
const connection = await connect({ servers: ${JSON.stringify(natsUrl)} });
const send = (bound) =>
  sendRelayFrame({
    connection,
    newHeaders: headers,
    sessionID: ${JSON.stringify(sid)},
    subject: ${JSON.stringify(subject)},
    payload: StringCodec().encode(JSON.stringify({ event_id: "evt-alone" })),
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
      const session = await connect({ servers: natsUrl ?? "" });
      cleanup.push(() => session.close());
      const frames = session.subscribe(deliverSubject(sid));
      void (async () => {
        for await (const message of frames) {
          if (message.headers?.get(RelayHeader.probe) === "1") {
            if (message.reply) message.respond(codec.encode("done"));
            continue;
          }
          answer(message);
        }
      })();
      await session.flush();
    };
    const answers = (sid: string, word: string): Promise<void> =>
      listens(sid, (frame) => frame.respond(codec.encode(word)));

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
    const sid = `silent-503-${randomUUID()}`;
    await listens(sid, () => undefined);
    const [[unheardOutcome, unheardBounded], [silentOutcome, silentBounded]] = await Promise.all([
      sentAlone(unheard),
      sentAlone(sid),
    ]);

    expect(unheardOutcome).toMatch(new RegExp(`${unheard} took no relay frame on \\S+: .*503`));
    expect(unheardBounded).toMatch(
      new RegExp(`${unheard} took no relay frame .* within \\d+ ms: .*503`)
    );

    expect(silentOutcome).toMatch(
      new RegExp(`${sid} took no relay frame on \\S+: .*still unanswered`)
    );
    const noRespondersCause =
      /took no relay frame on \S+(?: within \d+ ms)?: .*(?:\b503\b|no responders)/i;
    expect(silentOutcome).not.toMatch(noRespondersCause);
    expect(silentBounded).toMatch(
      new RegExp(`${sid} took no relay frame .* within \\d+ ms: .*TIMEOUT`)
    );
    expect(silentBounded).not.toMatch(noRespondersCause);
  },
  RELAY_ROW_GUARD_MS
);

const jetStreamUrl =
  process.env.LEGION_TEST_NATS_URLS?.split(",")[0] ||
  (natsUrl !== undefined && (await runsJetStream(natsUrl)) ? natsUrl : undefined);

async function runsJetStream(url: string): Promise<boolean> {
  const probe = await connect({ servers: url });
  try {
    await probe.jetstreamManager();
    return true;
  } catch (error) {
    if (error instanceof Error && "code" in error && error.code === "503") return false;
    throw error;
  } finally {
    await probe.close();
  }
}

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

jetStream.test(
  "two cases that delete the same stream on the relay subjects at once both go on, and none is left",
  async () => {
    const connection = await connect({ servers: jetStreamUrl ?? "" });
    cleanup.push(() => connection.close());
    const manager = await connection.jetstreamManager();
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
  },
  60_000
);

jetStream.test(
  "a stream on the relay subjects made again after its delete fails the call, naming it",
  async () => {
    const connection = await connect({ servers: jetStreamUrl ?? "" });
    cleanup.push(() => connection.close());
    const manager = await connection.jetstreamManager();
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
  },
  60_000
);

const THIS_FILE = "packages/pi-legion/extensions/controller-start-omp.test.ts";

interface StartTurn {
  readonly turnCount: number;
}

async function observeStartTurn(): Promise<StartTurn> {
  const session = await startController();
  const start = await session.nextTurn("the start turn's model request");
  await session.shows(
    "the start message and the busy row on screen while the start turn's request is held",
    START_MESSAGE,
    BUSY
  );
  start.reply("Start procedure done.");
  await settledOn(session, "Start procedure done.");
  return { turnCount: session.turns.length };
}

test.skipIf(skip)(
  "the start turn runs after startup and the TUI shows it",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const { turnCount } = await observeAction(
      { file: THIS_FILE, name: "the start turn runs after startup and the TUI shows it" },
      observeStartTurn
    );
    expect(turnCount).toBe(1);
  },
  COLD_PANE_GUARD_MS
);

interface TypedDuringStart {
  readonly typed: string;
  readonly turnsWhenQueued: number;
  readonly next: Request;
}

async function observeTypedDuringStart(): Promise<TypedDuringStart> {
  const session = await startController();
  const start = await session.nextTurn("the start turn's model request");
  await session.shows("the busy row while the start turn's request is held", START_MESSAGE, BUSY);
  const typed = `TYPED-${randomUUID().slice(0, 8)}`;
  session.terminal.write(typed);
  await session.shows("the typed text in the composer", typed);
  session.terminal.write("\r");
  await session.shows("the typed text queued as a steer", "Steering", `1. ${typed}`);
  const turnsWhenQueued = session.turns.length;

  start.reply("Start procedure done.");
  const next = await session.nextTurn("the typed message's model request");
  next.reply("Typed message answered.");
  await settledOn(session, "Typed message answered.");
  return { typed, turnsWhenQueued, next: next.request };
}

test.skipIf(skip)(
  "the operator can type during the start turn",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const { typed, turnsWhenQueued, next } = await observeAction(
      { file: THIS_FILE, name: "the operator can type during the start turn" },
      observeTypedDuringStart
    );
    expect(turnsWhenQueued).toBe(1);

    const held = conversation(next);
    const startAt = held.indexOf(START_MESSAGE_JSON);
    expect(startAt).toBeGreaterThanOrEqual(0);
    expect(held.indexOf(typed)).toBeGreaterThan(startAt);
    expect(newestMessage(next.body)).toContain(typed);
  },
  COLD_PANE_GUARD_MS
);

interface InterruptedStart {
  readonly turnsAfterWindow: number;
  readonly probe: string;
  readonly next: Request;
  readonly turns: number;
}

async function observeInterruptedStart(): Promise<InterruptedStart> {
  const session = await startController();
  await session.nextTurn("the start turn's model request");
  await session.shows("the busy row while the start turn's request is held", START_MESSAGE, BUSY);
  session.terminal.write("\x1b");
  const noRequestAfterStart = (): undefined => {
    const extra = session.turns[1];
    if (extra !== undefined) {
      throw new Error(
        `a model request came before the probe, on ${newestMessage(extra.request.body)}`
      );
    }
    return undefined;
  };
  await session.until("the interrupted start turn's assistant entry", async () => {
    noRequestAfterStart();
    return (await session.messages()).find(
      ({ message }) =>
        message.role === "assistant" &&
        message.stopReason === "aborted" &&
        message.errorMessage === "Interrupted by user"
    );
  });
  await session.until("the busy row to leave the screen", () => {
    noRequestAfterStart();
    return session.terminal.screen().includes(BUSY) ? undefined : true;
  });
  await span(
    3_000,
    "a turn the host does not start leaves no state to read, and no later action marks a moment it would have come by: only a quiet window with no Messages request shows the absence"
  );
  const turnsAfterWindow = session.turns.length;

  const probe = `PROBE-${randomUUID().slice(0, 8)}`;
  session.terminal.write(probe);
  await session.shows("the probe in the composer", probe);
  session.terminal.write("\r");
  const next = await session.nextTurn("the probe's model request");
  next.reply("Probe answered.");
  await session.until("the session to settle on the probe's reply", async () => {
    const extra = session.turns[2];
    if (extra !== undefined) {
      throw new Error(
        `a model request came after the probe, on ${newestMessage(extra.request.body)}`
      );
    }
    return (await isSettledOn(session, "Probe answered.")) ? true : undefined;
  });
  return { turnsAfterWindow, probe, next: next.request, turns: session.turns.length };
}

test.skipIf(skip)(
  "Esc interrupts the start turn",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const { turnsAfterWindow, probe, next, turns } = await observeAction(
      { file: THIS_FILE, name: "Esc interrupts the start turn" },
      observeInterruptedStart
    );
    expect(turnsAfterWindow).toBe(1);
    expect(newestMessage(next.body)).toContain(probe);
    expect(turns).toBe(2);
  },
  COLD_PANE_GUARD_MS
);

type MessageEntry = z.infer<typeof MessageEntrySchema>;

interface StartOnce {
  readonly start: Request;
  readonly turns: readonly Request[];
  readonly lines: readonly string[];
  readonly messages: readonly MessageEntry[];
}

async function observeStartOnce(): Promise<StartOnce> {
  const session = await startController();
  const start = await session.nextTurn("the start turn's model request");
  start.reply("Start procedure done.");
  await settledOn(session, "Start procedure done.");
  const turns = session.turns.map(({ request }) => request);
  await session.transcriptWhole();
  const lines = await session.transcriptLines();
  const messages = await session.messages();
  return { start: start.request, turns, lines, messages };
}

test.skipIf(skip)(
  "the start message starts the first turn, once",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const { start, turns, lines, messages } = await observeAction(
      { file: THIS_FILE, name: "the start message starts the first turn, once" },
      observeStartOnce
    );
    const prompt = ownMessages(start.body).find((message) =>
      JSON.stringify(message).includes(START_MESSAGE_JSON)
    );
    expect(prompt).toMatchObject({ role: "user" });
    expect(conversation(start)).not.toContain(CONTROLLER_START_TAG);
    expect(ToolListSchema.parse(start.body).tools.map(({ name }) => name)).toContain("ask");

    for (const request of turns) {
      expect(JSON.stringify(request.body)).not.toContain(START_COMMAND);
    }
    expect(lines.filter((line) => line.includes(START_COMMAND))).toEqual([]);
    const entries = messages.filter(({ message }) => message.role === "user");
    expect(entries[0]?.message.tag).toBe(CONTROLLER_START_TAG);
    const userMessages = entries.map((entry) => JSON.stringify(entry));
    expect(userMessages[0]).toContain(START_MESSAGE_JSON);
    expect(userMessages.filter((entry) => entry.includes(START_MESSAGE_JSON))).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);

interface ClaimRefusal {
  readonly turnsAfterWindow: number;
  readonly typed: string;
  readonly first: Request;
  readonly turns: number;
}

async function observeClaimRefusal(): Promise<ClaimRefusal> {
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
  const turnsAfterWindow = session.turns.length;
  const typed = `TYPED-${randomUUID().slice(0, 8)}`;
  session.terminal.write(typed);
  await session.shows("the typed text in the composer", typed);
  session.terminal.write("\r");
  const first = await session.nextTurn("the first model request after the refusal");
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
  return { turnsAfterWindow, typed, first: first.request, turns: session.turns.length };
}

test.skipIf(skip)(
  "the operator sees a claim refusal",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const { turnsAfterWindow, typed, first, turns } = await observeAction(
      { file: THIS_FILE, name: "the operator sees a claim refusal" },
      observeClaimRefusal
    );
    expect(turnsAfterWindow).toBe(0);
    expect(conversation(first)).not.toContain(START_MESSAGE_JSON);
    expect(newestMessage(first.body)).toContain(typed);
    expect(turns).toBe(1);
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

interface BusyClaim {
  readonly firstWait: number;
  readonly landed: boolean;
}

async function observeBusyClaim(): Promise<BusyClaim> {
  let landed = false;
  const session = await startController(
    {
      roleSetBusy: () => true,
      onRoleClaim: () => {
        landed = true;
      },
    },
    CONTROLLER_ARGS,
    { roleClaimRetryFirstDelayMs: BUSY_FIRST_DELAY_MS }
  );
  const firstWait = await firstBusyWait(session);
  await session.shows(
    "the busy claim's failure on screen",
    "the controller claim failed",
    "/legion-claim-controller"
  );
  return { firstWait, landed };
}

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a person's controller claim the listener keeps answering 503 shows each wait and then fails on screen",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const { firstWait, landed } = await observeAction(
      {
        file: THIS_FILE,
        name: "a person's controller claim the listener keeps answering 503 shows each wait and then fails on screen",
      },
      observeBusyClaim
    );
    expect(firstWait).toBe(BUSY_FIRST_DELAY_MS);
    expect(landed).toBe(false);
  },
  COLD_PANE_GUARD_MS
);

interface BusyClaimControl {
  readonly firstWait: number;
  readonly claims: number;
}

async function observeBusyClaimControl(): Promise<BusyClaimControl> {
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
  const firstWait = await firstBusyWait(session);
  await settled("the role claim the listener takes after its 503s", landed.promise);
  return { firstWait, claims };
}

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "control: a person's controller claim the listener answers 503 once and then takes claims the role",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const { firstWait, claims } = await observeAction(
      {
        file: THIS_FILE,
        name: "control: a person's controller claim the listener answers 503 once and then takes claims the role",
      },
      observeBusyClaimControl
    );
    expect(firstWait).toBe(BUSY_FIRST_DELAY_MS);
    expect(claims).toBe(LISTENER_CALL_ATTEMPTS + 1);
  },
  COLD_PANE_GUARD_MS
);

async function observeRefusedReclaim(fixture: unknown): Promise<void> {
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
  await session.until("the re-claim's registration", () => (registrations >= 2 ? true : undefined));
  await session.shows(
    "the re-claim's refusal on screen after /new",
    "re-claiming the controller for this session failed",
    "capability revoked"
  );
}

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
    await observeAction(
      { file: THIS_FILE, name: "the operator sees a refused re-claim after /new" },
      () => observeRefusedReclaim(fixture)
    );
  },
  COLD_PANE_GUARD_MS
);

interface HandOver {
  readonly switched: string;
  readonly reclaimed: Record<string, unknown>;
  readonly start: Request;
  readonly replacedUsers: readonly string[] | undefined;
  readonly newUsers: readonly string[] | undefined;
  readonly turns: number;
}

async function observeHandOver(fixture: unknown): Promise<HandOver> {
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
    "New session started",
    "the session changed while the controller claim ran"
  );

  const start = await session.nextTurn("the start turn's model request");
  const reclaimed = await session.until("the re-claim's registration", () => registrations[1]);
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
  return {
    switched,
    reclaimed,
    start: start.request,
    replacedUsers,
    newUsers,
    turns: session.turns.length,
  };
}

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
    const { switched, reclaimed, start, replacedUsers, newUsers, turns } = await observeAction(
      {
        file: THIS_FILE,
        name: "the operator sees the hand-over notice after a /new during the start claim",
      },
      () => observeHandOver(fixture)
    );

    expect(reclaimed.sessionId).toBe(switched);
    expect(conversation(start)).toContain(START_MESSAGE_JSON);

    expect(newUsers?.[0]).toContain(START_MESSAGE_JSON);
    expect(newUsers?.filter((entry) => entry.includes(START_MESSAGE_JSON))).toHaveLength(1);
    expect(replacedUsers).toEqual([]);
    expect(turns).toBe(1);
  },
  COLD_PANE_GUARD_MS
);

interface ReclaimFromSubagent {
  readonly focusedView: string;
  readonly screenBeforeHub: string;
}

async function observeReclaimFromSubagent(fixture: unknown): Promise<ReclaimFromSubagent> {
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
      return (
        messages.includes("Reply with done.") &&
        !messages.includes(START_MESSAGE_JSON) &&
        !system.includes("Label the delegated work")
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
  const screenBeforeHub = session.terminal.screen();

  session.terminal.write("\x1ba");
  await session.shows("the agent hub with the running subagent", "Agent Hub", "1 running");
  session.terminal.write("\r");
  await session.shows("the subagent's view focused", focusedView, "Reply with done.");

  session.terminal.write("\x1bn");
  await session.until("the re-claim's registration", () => (registrations >= 2 ? true : undefined));
  await session.shows(
    "the re-claim's refusal on screen after /new from the focused view",
    "New session started",
    "re-claiming the controller for this session failed",
    "capability revoked"
  );
  return { focusedView, screenBeforeHub };
}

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
    const { focusedView, screenBeforeHub } = await observeAction(
      {
        file: THIS_FILE,
        name: "the operator sees a refused re-claim after /new from a focused subagent view",
      },
      () => observeReclaimFromSubagent(fixture)
    );
    expect(screenBeforeHub).not.toContain(focusedView);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a peer card and a legacy daemon notice that arrive while the start turn runs each reach the operator after the start prompt",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const noticeRegistration = newHold();
    const inbound = await controllerInbound(setup().nats);
    let sid: string | undefined;
    const session = await startController({
      onRoleClaim: (claimed) => {
        sid = claimed;
      },
      onNoticeInterest: () => noticeRegistration.wait(),
      fault: inbound.fault,
    });
    cleanup.push(async () => noticeRegistration.release());
    await session.until("the registration after the controller topic's subscription", () =>
      noticeRegistration.reached() ? true : undefined
    );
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
    noticeRegistration.release();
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

interface DaemonStartCard {
  readonly cardSummary: string;
  readonly turnsBeforeReady: number;
  readonly streamingBeforeStart: boolean;
  readonly turnsBeforeStart: number;
  readonly start: Request;
  readonly wake: Request;
  readonly turns: number;
}

async function observeDaemonStartCard(nats: string): Promise<DaemonStartCard> {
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
  const inbound = await controllerInbound(nats);
  const { card, taken } = inbound.card(claimed, "daemon-startup");
  await taken;
  await inbound.repeat(claimed, card);
  const turnsBeforeReady = session.turns.length;
  ready.release();

  await session.state();
  const streamingBeforeStart = (await session.state()).isStreaming;
  const turnsBeforeStart = session.turns.length;
  session.deliver(START_MESSAGE);

  const start = await session.nextTurn("the first model request");
  start.reply("Start procedure done.");

  const wake = await session.nextTurn("the startup wake's model request");
  wake.reply("Read the startup card.");
  await session.until("the session to settle", async () =>
    (await session.state()).isSettled ? true : undefined
  );
  return {
    cardSummary: card.summary,
    turnsBeforeReady,
    streamingBeforeStart,
    turnsBeforeStart,
    start: start.request,
    wake: wake.request,
    turns: session.turns.length,
  };
}

test.skipIf(skip)(
  "the daemon-launched controller's start prompt is its first turn, and a startup card's wake runs after it",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const { nats } = setup();
    const {
      cardSummary,
      turnsBeforeReady,
      streamingBeforeStart,
      turnsBeforeStart,
      start,
      wake,
      turns,
    } = await observeAction(
      {
        file: THIS_FILE,
        name: "the daemon-launched controller's start prompt is its first turn, and a startup card's wake runs after it",
      },
      () => observeDaemonStartCard(nats)
    );
    expect(turnsBeforeReady).toBe(0);

    expect(streamingBeforeStart).toBe(false);
    expect(turnsBeforeStart).toBe(0);

    expect(ToolListSchema.parse(start.body).tools.map(({ name }) => name)).not.toContain("ask");
    const first = conversation(start);
    expect(first).toContain(START_MESSAGE_JSON);
    expect(first).not.toMatch(WAKE_TEXT);
    expect(first.indexOf(cardSummary)).toBeGreaterThanOrEqual(0);
    expect(first.indexOf(cardSummary)).toBeLessThan(first.indexOf(START_MESSAGE_JSON));

    expect(conversation(wake)).toContain(WAKE_ONE);
    expect(turns).toBe(2);
  },
  COLD_PANE_GUARD_MS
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
