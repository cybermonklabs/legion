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

// The control for every `await taken` above: that promise is what a case reads as "the session
// took the frame", so it has to resolve when a session takes the frame and fail, by its own
// cause, every way a session takes none. One half per row of `relayFirstAnswers`
// (packages/pi-shared/test/omp-harness.ts), which is where those meanings are written, read from
// the table itself so a word the protocol gains gets its half the moment it gains a row, and
// three more halves beside them -
//
//   - `received`, the one row that takes: the send resolves with that word.
//   - every other row - `progress`, `done` and `nak` today - each refused by name with its own
//     meaning out of the table.
//   - a word the table does not hold, refused for being in none of its rows, so a word nobody
//     has met yet is not read as a take by default.
//   - an id nothing subscribes, where the server answers 503 no responders.
//   - a session that takes the frame and never answers, where the send's request is still out
//     when its deadline comes.
//
// The last two are held to their own cause, since the relay names both in the same words and
// carries the cause it last met: a half pointed at the wrong subject - main's
// `notifications.agent.<sid>`, where no session listens for a frame - reads as the no-responders
// half and is caught rather than passing as the silent half. Neither ends before the send's
// deadline, so each is sent from a process of its own (`sentAlone`) whose deadline is a few
// seconds off rather than at this row's guard, and the two processes run at once, the silent
// half's once its session listens: each half reads only its own process's lines, so neither
// waits out the other's deadlines. Each process sends the frame twice: once on the row's
// deadline, the path every send of this file takes, and once on a bound of its own (`withinMs`,
// `sendRelayFrameWithin`), the path the Envoy card rows and the background subagent row send on,
// which names the cause the last of its one-second requests met: the server's 503
// for the id nobody holds, nats.js's TIMEOUT for the session that never answers. The case needs
// the NATS server and not the binary, so it runs wherever one is configured. Its guard holds
// those two processes, each a Bun start and a connect before its two sends of a few seconds, so
// it takes one of its own, past Bun's 5000 ms default: `useRowGuard` for the shared wait's
// deadline and the same value as `test`'s third argument.
/** How far off the deadline of each send of the process `sentAlone` sends from lies. */
const ALONE_SEND_MS = 3_000;
const RELAY_ROW_GUARD_MS = ALONE_SEND_MS * 4 + 60_000;
test.skipIf(natsUrl === undefined && !onActions)(
  "a relay frame is answered by the session that takes it, and refused by its own cause when none does",
  async () => {
    useRowGuard(RELAY_ROW_GUARD_MS);
    const connection = await connect({ servers: natsUrl ?? "" });
    cleanup.push(() => connection.close());
    // Every half below turns on who answers a relay subject, so none may be a stream that
    // another suite left on this server (`deleteRelayCapturingStreams`).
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
    /**
     * The same send to `sid`, made by a process of its own, twice: what the send on the deadline
     * ended with, then what the send on a bound of its own (`withinMs`) ended with. That process
     * is no `bun test`, so it waits by LEGION_PROOF_DEADLINE_MS (`@legion/test-fixtures/wait`),
     * which it sets `ALONE_SEND_MS` off once it has connected and again before the second send,
     * which takes what is left of that deadline as its bound, as the card rows do: a loaded
     * machine's slow start of the process then spends none of a send's own time, so the
     * no-responders half meets its 503 inside it.
     */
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

    // One session on its own deliver subject, answering each frame as the half wants: the word it
    // writes, on its own connection as a session answers, or nothing at all for the half whose
    // session takes the frame and never answers. A listener's connection probe on that subject
    // (`RelayHeader.probe`) is no frame: it is answered `done`, as a session's consumer delivery
    // answers it before it decodes anything, and reaches no half.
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

    // A session takes the frame on its own deliver subject and answers it as a session does, so
    // this half is what `await taken` means everywhere else in this file, and the word itself is
    // read rather than the fact that a reply came.
    const heard = `heard-${randomUUID()}`;
    await answers(heard, "received");
    expect(await send(heard)).toBe("received");

    // Every row of `relayFirstAnswers` that is no take, read from the table rather than from a
    // list of its own, so a word the protocol gains gets a half here the moment it gains a row;
    // then a word outside the table, which is refused for being in none of its rows.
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
    // Include 503 in the ID to check that only the error cause is matched.
    const sid = `silent-503-${randomUUID()}`;
    // Taken and never answered: the send's one request is still out when its deadline comes.
    await listens(sid, () => undefined);
    // Neither half ends before its sends' deadlines, so the two processes send at once.
    const [[unheardOutcome, unheardBounded], [silentOutcome, silentBounded]] = await Promise.all([
      sentAlone(unheard),
      sentAlone(sid),
    ]);

    // The send on the deadline names the subject and its cause with no bound of its own between
    // them (`took no relay frame on <subject>: <cause>`), which only the catch of its wait's
    // deadline writes; the send on a bound of its own names that bound (`within <n> ms`).
    expect(unheardOutcome).toMatch(new RegExp(`${unheard} took no relay frame on \\S+: .*503`));
    expect(unheardBounded).toMatch(
      new RegExp(`${unheard} took no relay frame .* within \\d+ ms: .*503`)
    );

    expect(silentOutcome).toMatch(
      new RegExp(`${sid} took no relay frame on \\S+: .*still unanswered`)
    );
    // A session that never subscribed is the unheard half above, whose send meets a 503: the
    // cause text names that error beside "still unanswered" when an earlier request met it, so
    // the silent half refuses it, and holds that the one request out was taken.
    const noRespondersCause =
      /took no relay frame on \S+(?: within \d+ ms)?: .*(?:\b503\b|no responders)/i;
    expect(silentOutcome).not.toMatch(noRespondersCause);
    // On a bound of its own each request waits a second, so the cause the last one met is
    // nats.js's own timeout, and never a 503.
    expect(silentBounded).toMatch(
      new RegExp(`${sid} took no relay frame .* within \\d+ ms: .*TIMEOUT`)
    );
    expect(silentBounded).not.toMatch(noRespondersCause);
  },
  RELAY_ROW_GUARD_MS
);

/**
 * The NATS server with JetStream that the two cases below make a stream on: the first of
 * LEGION_TEST_NATS_URLS, which //packages/pi-legion:bun_test_plugin's nats_jetstream service gives
 * (bazel/go/services.bzl), else LEGION_TEST_NATS_URL where that server runs JetStream, as a pod's
 * `nats-server -js` does. The target's nats service, which the panes and the relay case above read
 * as LEGION_TEST_NATS_URL, runs no JetStream, so no stream can capture a relay subject there and
 * `deleteRelayCapturingStreams` deletes nothing (the relay case above runs that path).
 */
const jetStreamUrl =
  process.env.LEGION_TEST_NATS_URLS?.split(",")[0] ||
  (natsUrl !== undefined && (await runsJetStream(natsUrl)) ? natsUrl : undefined);

/** Whether the NATS server at `url` runs JetStream. */
async function runsJetStream(url: string): Promise<boolean> {
  const probe = await connect({ servers: url });
  try {
    await probe.jetstreamManager();
    return true;
  } catch (error) {
    // nats.js answers a server with no JetStream with the code "503".
    if (error instanceof Error && "code" in error && error.code === "503") return false;
    throw error;
  } finally {
    await probe.close();
  }
}

/** Without a JetStream server the two cases skip outside CI and fail under GITHUB_ACTIONS, naming
 *  what is missing (hostGate): the CI target starts one, so a skip there would be a pass that
 *  tested nothing, and the remote cache would keep it. */
const jetStream = hostGate({
  reason:
    jetStreamUrl === undefined
      ? "No NATS server with JetStream: LEGION_TEST_NATS_URLS names none, and LEGION_TEST_NATS_URL names none or one without JetStream."
      : "",
});

/**
 * A stream of the case's own on one relay subject of its own, which `deleteRelayCapturingStreams`
 * lists as it lists ENVOY_NOTIFICATIONS (its filter is `deliverSubject("*")`), and which takes no
 * frame of any other case: a stream on all of `notifications.>` would answer the frames of the
 * files pi-legion's `bun test --parallel` runs beside this one, which is the failure the helper is
 * for. Deleted when the case ends, a delete that finds it gone included.
 */
function ownRelayStream(
  manager: JetStreamManager,
  label: string
): { readonly name: string; readonly subjects: string[] } {
  const id = randomUUID();
  const stream = { name: `${label}_${id}`, subjects: [deliverSubject(`${label}-${id}`)] };
  cleanup.push(() => deleteIfThere(manager, stream.name));
  return stream;
}

/** Deletes `name` if the server holds it, so the case leaves none. */
async function deleteIfThere(manager: JetStreamManager, name: string): Promise<void> {
  await manager.streams.delete(name).catch((error: unknown) => {
    if (!(error instanceof Error && error.message.includes("stream not found"))) throw error;
  });
}

/** How often each case below makes its interleaving again before it says the interleaving never
 * happened. Another case's call of the helper on the same server can take the stream first, which
 * is no interleaving of this case's own; nothing else makes one try differ from the next. */
const OWN_STREAM_TRIES = 5;

// pi-legion's `bun test --parallel` runs files side by side, so two cases can call
// `deleteRelayCapturingStreams` at once on a server that holds a stream capturing a relay subject.
// Both list it, the first delete takes it, and the second is answered "stream not found". The case
// makes that interleaving rather than waiting for it to happen: each call's first list is answered
// only once both calls have theirs. It holds that both calls go on, and that the stream is gone,
// once the two deletes of it were answered one taken and one "stream not found", which is the
// interleaving made.
jetStream.test(
  "two cases that delete the same stream on the relay subjects at once both go on, and none is left",
  async () => {
    const connection = await connect({ servers: jetStreamUrl ?? "" });
    cleanup.push(() => connection.close());
    const manager = await connection.jetstreamManager();
    const stream = ownRelayStream(manager, "TWO_CALLS");
    for (let attempt = 1; ; attempt += 1) {
      // A stream another suite left on all of `notifications.>` would refuse this one as an
      // overlap, and so would this case's own from a try before, so each try starts with none.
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
              // The helper's requests carry no header set.
              reply = await connection.request(subject, payload, {
                timeout: options?.timeout ?? 5_000,
              });
            } catch (error) {
              // A call that fails before its list must not hold the other call's list forever.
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

// The control of the case above: a stream that captures a relay subject and is there after the
// deletes fails the call, by name, however its delete was answered. The stream is made again as
// soon as its delete is answered, before the call lists the streams again.
jetStream.test(
  "a stream on the relay subjects made again after its delete fails the call, naming it",
  async () => {
    const connection = await connect({ servers: jetStreamUrl ?? "" });
    cleanup.push(() => connection.close());
    const manager = await connection.jetstreamManager();
    const stream = ownRelayStream(manager, "REMADE");
    for (let attempt = 1; ; attempt += 1) {
      // A stream another suite left on all of `notifications.>` would refuse this one as an
      // overlap, and so would this case's own from a try before, so each try starts with none.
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

/** This file as a timing driver names its rows, from the repository's root. Each case that starts
 * a controller hands `observeAction` its own title, the full name the driver selects it by, and
 * asserts on what the action returned once the action's time is recorded. */
const THIS_FILE = "packages/pi-legion/extensions/controller-start-omp.test.ts";

/** What the case's controller showed, read where the case reads it: what the case asserts on, and
 * all it asserts on. */
interface StartTurn {
  /** How many Messages requests the stand-in had taken once the session settled on the start
   * turn's reply. */
  readonly turnCount: number;
}

/**
 * The whole action of the case: starts the controller, takes the start turn's model request,
 * waits for the start message and the busy row on screen while it is held, answers it, waits for
 * the session to settle on the reply, and counts the requests. It asserts nothing.
 */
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

/** What the operator's typing during the start turn left, each part read where the case reads it:
 * what the case asserts on, and all it asserts on. */
interface TypedDuringStart {
  /** The text the case typed. */
  readonly typed: string;
  /** How many Messages requests the stand-in had taken once the typed text showed queued as a
   * steer, before the start turn was answered. */
  readonly turnsWhenQueued: number;
  /** The model request of the typed message's turn. */
  readonly next: Request;
}

/**
 * The whole action of the case: starts the controller, takes the start turn's model request,
 * waits for the busy row, types into the composer and sends it, waits for the text queued as a
 * steer and counts the requests, answers the start turn, takes and answers the typed message's
 * request, and waits for the session to settle on that reply. It asserts nothing.
 */
async function observeTypedDuringStart(): Promise<TypedDuringStart> {
  const session = await startController();
  const start = await session.nextTurn("the start turn's model request");
  await session.shows("the busy row while the start turn's request is held", START_MESSAGE, BUSY);
  const typed = `TYPED-${randomUUID().slice(0, 8)}`;
  session.terminal.write(typed);
  // Enter only once the composer holds the text, so the keystrokes reach the TUI as typing.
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

/** What the interrupted start turn left, each part read where the case reads it: what the case
 * asserts on, and all it asserts on. */
interface InterruptedStart {
  /** How many Messages requests the stand-in had taken at the end of the quiet window after the
   * interrupt. */
  readonly turnsAfterWindow: number;
  /** The text the case typed once that window had passed. */
  readonly probe: string;
  /** The probe's model request. */
  readonly next: Request;
  /** How many Messages requests the stand-in had taken once the session settled on the probe's
   * reply. */
  readonly turns: number;
}

/**
 * The whole action of the case: starts the controller, takes the start turn's model request,
 * waits for the busy row, presses Esc, waits for the interrupted turn's assistant entry and for
 * the busy row to leave the screen, holds a quiet window and counts the requests, types a probe,
 * takes and answers its model request, waits for the session to settle on that reply, and counts
 * the requests. A model request after the start turn's and before the probe's, or after the
 * probe's, ends the wait it comes in. It asserts nothing.
 */
async function observeInterruptedStart(): Promise<InterruptedStart> {
  const session = await startController();
  await session.nextTurn("the start turn's model request");
  await session.shows("the busy row while the start turn's request is held", START_MESSAGE, BUSY);
  // A lone ESC byte is the Esc key. Oh My Pi aborts the held request's connection itself; the
  // stand-in answers it at cleanup.
  session.terminal.write("\x1b");
  // A Messages request after the start turn's, before the probe below is typed, is a turn the
  // host started on its own after the abort: each wait until the probe fails on it at once.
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
  // The proposition is that the interrupted session starts no further turn, and a host that
  // does nothing emits no signal to await.
  await span(
    3_000,
    "a turn the host does not start leaves no state to read, and no later action marks a moment it would have come by: only a quiet window with no Messages request shows the absence"
  );
  const turnsAfterWindow = session.turns.length;

  // A turn the host starts after that window is caught by the operator's own message, typed
  // once the window has passed, as the RPC abort row's probe does: such a turn would be the
  // second Messages request, ahead of the probe's, or a third once the probe's turn has settled.
  const probe = `PROBE-${randomUUID().slice(0, 8)}`;
  session.terminal.write(probe);
  // Enter only once the composer holds the text, so the keystrokes reach the TUI as typing.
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

/** One message entry of a controller's transcript (`MessageEntrySchema`). */
type MessageEntry = z.infer<typeof MessageEntrySchema>;

/** What the start turn left, each part read where the case reads it: what the case asserts on,
 * and all it asserts on. */
interface StartOnce {
  /** The start turn's model request. */
  readonly start: Request;
  /** Every Messages request once the session settled on the start turn's reply. */
  readonly turns: readonly Request[];
  /** The transcript's lines, read once it ended on a finished line. */
  readonly lines: readonly string[];
  /** The transcript's message entries, read right after those lines. */
  readonly messages: readonly MessageEntry[];
}

/**
 * The whole action of the case: starts the controller, takes and answers the start turn's model
 * request, waits for the session to settle on the reply, and reads every request, the
 * transcript's lines once it ends on a finished line, and its message entries. It asserts
 * nothing.
 */
async function observeStartOnce(): Promise<StartOnce> {
  const session = await startController();
  const start = await session.nextTurn("the start turn's model request");
  start.reply("Start procedure done.");
  await settledOn(session, "Start procedure done.");
  const turns = session.turns.map(({ request }) => request);
  // An absence read: the start command's word must be nowhere in the transcript. It waits for
  // the transcript to end on a finished line first, since a line the host had not finished
  // would be withheld and read as the absence this asserts.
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
    // The tag marks the start in the session's journal alone: no request carries it.
    expect(conversation(start)).not.toContain(CONTROLLER_START_TAG);
    expect(ToolListSchema.parse(start.body).tools.map(({ name }) => name)).toContain("ask");

    for (const request of turns) {
      expect(JSON.stringify(request.body)).not.toContain(START_COMMAND);
    }
    // An absence read, of the transcript once it ended on a finished line (`observeStartOnce`).
    expect(lines.filter((line) => line.includes(START_COMMAND))).toEqual([]);
    const entries = messages.filter(({ message }) => message.role === "user");
    expect(entries[0]?.message.tag).toBe(CONTROLLER_START_TAG);
    const userMessages = entries.map((entry) => JSON.stringify(entry));
    expect(userMessages[0]).toContain(START_MESSAGE_JSON);
    expect(userMessages.filter((entry) => entry.includes(START_MESSAGE_JSON))).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);

/** What the refused claim left, each part read where the case reads it: what the case asserts on,
 * and all it asserts on. */
interface ClaimRefusal {
  /** How many Messages requests the stand-in had taken at the end of the quiet window after the
   * refusal showed. */
  readonly turnsAfterWindow: number;
  /** The text the case typed once that window had passed. */
  readonly typed: string;
  /** The first model request after the refusal. */
  readonly first: Request;
  /** How many Messages requests the stand-in had taken once the typed text's turn settled. */
  readonly turns: number;
}

/**
 * The whole action of the case: starts the controller with its registration refused, waits for
 * the refusal's warning on screen, holds a quiet window and counts the requests, types a message
 * once that window has passed, takes and answers its model request, waits for its turn to settle
 * with no request after it, and counts the requests. It asserts nothing.
 */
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
  // The proposition is that the refused claim sends no start message, and a send that never
  // happens emits no signal to await.
  await span(
    3_000,
    "a start message the refused claim does not send leaves no state to read, and no later action marks a moment it would have come by: only a quiet window with no Messages request shows the absence"
  );
  const turnsAfterWindow = session.turns.length;
  // A start message sent after that window is caught by the operator's own message, typed once
  // the window has passed: such a message would stand ahead of it in the session, so the first
  // model request would carry the start message, as the start turn's own or ahead of the typed
  // text. A request after the typed text's, before its turn has settled, fails the wait for that
  // settle at once; once settled, the typed text's is the only request.
  const typed = `TYPED-${randomUUID().slice(0, 8)}`;
  session.terminal.write(typed);
  // Enter only once the composer holds the text, so the keystrokes reach the TUI as typing.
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

// The claim runs from the start command, after startup, in the terminal the operator reads: a
// refusal there is shown as one warning naming the daemon's answer and the command that claims
// again, and no start message is sent, so the operator's next message is the first the model gets.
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

// A claim the listener answers 503 wrote nothing, and a person's claim makes it again after a
// growing wait, each wait on screen with its attempt, until a counted number of tries: then the
// command fails with the listener's answer where the person reads it. The start message goes out
// before the role claim (`claimWith`), so it is sent either way. The listener answers 503 to each
// transport attempt of a claim (LISTENER_CALL_ATTEMPTS), so a claim answered 503 costs that many
// requests. The control is a listener that answers one claim's attempts 503 and then takes the
// claim: the wait shows, and the role lands. Both panes wait BUSY_FIRST_DELAY_MS first, not 1 s,
// and the first wait's line on screen names it, so a pane that ignored the setting fails both.

/** The first wait of the busy claim, as its line on screen names it (`claiming it again in <n>
 *  ms`, `claimRoleAgainOnBusy`), once the screen shows that line. */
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

/** What the busy claim left, each part read where the case reads it: what the case asserts on, and
 * all it asserts on. */
interface BusyClaim {
  /** The first wait of the claim, as its line on screen named it (`firstBusyWait`). */
  readonly firstWait: number;
  /** Whether the stand-in had taken the controller role's claim once the failure showed. */
  readonly landed: boolean;
}

/**
 * The whole action of the case: starts the controller against a listener that answers every
 * claim of the role 503, with `BUSY_FIRST_DELAY_MS` as the claim's first wait, reads that wait
 * on screen, waits for the claim's failure on screen, and reads whether the role's claim landed.
 * It asserts nothing.
 */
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

/** What the control's claim left, each part read where the case reads it: what the case asserts
 * on, and all it asserts on. */
interface BusyClaimControl {
  /** The first wait of the claim, as its line on screen named it (`firstBusyWait`). */
  readonly firstWait: number;
  /** How many claims of the controller role the stand-in had been asked once it took one. */
  readonly claims: number;
}

/**
 * The whole action of the control: starts the controller against a listener that answers one
 * claim's attempts 503 and then takes the claim, with `BUSY_FIRST_DELAY_MS` as the claim's first
 * wait, reads that wait on screen, waits for the role's claim to land, and reads how many claims
 * were asked. It asserts nothing.
 */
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

/**
 * The whole action of the case, and its verdict: starts the controller with its first
 * registration answered from `fixture` and every later one refused, answers the start turn, types
 * `/new`, and waits for the re-claim's registration and for its refusal on screen. Those waits
 * are what the case asserts, so nothing is left to assert once it resolves.
 */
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

// A `/new` replaces the controller session, and pi-legion's session_switch handler claims the new
// session again. When the daemon refuses that re-claim, the operator is told in a warning naming
// the refusal (`reclaimAfterSessionChange`). Oh My Pi's `/new` awaits the session_switch handlers,
// then resets the transcript and clears the scrollback
// (command-controller.ts `#runNewSessionFlow` in the pinned build), so a notice the handler shows
// while it runs is wiped before the operator can read it. The new session's `legion` tool then
// refuses every call, and the screen does not say why.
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
    // The action's waits for the screen are the case's verdict: nothing is asserted after it.
    await observeAction(
      { file: THIS_FILE, name: "the operator sees a refused re-claim after /new" },
      () => observeRefusedReclaim(fixture)
    );
  },
  COLD_PANE_GUARD_MS
);

/** What the hand-over left, each part read where the case reads it: what the case asserts on, and
 * all it asserts on. */
interface HandOver {
  /** The new session's id, as its first listener request named it. */
  readonly switched: string;
  /** The body of the re-claim's registration. */
  readonly reclaimed: Record<string, unknown>;
  /** The start turn's model request. */
  readonly start: Request;
  /** The user messages of the replaced session's transcript, read once the new session's held
   * one. */
  readonly replacedUsers: readonly string[] | undefined;
  /** The user messages of the new session's transcript, read at that same point. */
  readonly newUsers: readonly string[] | undefined;
  /** How many Messages requests the stand-in had taken once both transcripts were read. */
  readonly turns: number;
}

/**
 * The whole action of the case: starts the controller with its first registration held, types
 * `/new` once that registration arrives, releases it once the new session's listener request
 * comes, waits for the hand-over notice on screen, takes the start turn's model request and the
 * re-claim's registration, answers the start turn and waits for its reply on screen, and reads
 * both sessions' user messages and counts the requests. It asserts nothing.
 */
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

  // Both files belong to the one live process, so an unfinished last line is withheld
  // (`completeLines`, dispatch://INFRA-2188) rather than parsed half-written.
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

// A `/new` typed while the start command's claim is in flight stops that claim at its
// registration, and the session change's re-claim registers the new session and sends the start
// message there, saying so in an info notice (`reclaimAfterSessionChange`). That claim ends while
// the `/new`'s session_switch handler still waits behind it, before Oh My Pi resets the transcript
// and clears the scrollback (command-controller.ts `#runNewSessionFlow` in the pinned build), so a
// notice it showed was wiped; the re-claim shows it once the `/new` has redrawn the screen. The
// first registration is held until the new session exists: Envoy's own session_switch handler,
// which runs before pi-legion's, names it to the listener.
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

    // The start message is the new session's first user message, and the replaced session has none.
    expect(newUsers?.[0]).toContain(START_MESSAGE_JSON);
    expect(newUsers?.filter((entry) => entry.includes(START_MESSAGE_JSON))).toHaveLength(1);
    expect(replacedUsers).toEqual([]);
    expect(turns).toBe(1);
  },
  COLD_PANE_GUARD_MS
);

/** What the focused subagent view showed, read where the case reads it: what the case asserts on
 * after its action, and all it asserts there. */
interface ReclaimFromSubagent {
  /** The status line's breadcrumb of the subagent's focused view. */
  readonly focusedView: string;
  /** The screen once the subagent's row showed in the Subagents panel, before the agent hub was
   * opened. */
  readonly screenBeforeHub: string;
}

/**
 * The whole action of the case: starts the controller with its re-claim refused and `/new` bound
 * to alt+n, answers the start turn with a `task` call and its request after that call, waits for
 * the subagent's own first request and its row in the Subagents panel, reads the screen, opens
 * the agent hub and focuses the subagent's view, presses alt+n, and waits for the re-claim's
 * registration and for its refusal on screen. Those waits after the screen's read are the rest of
 * the case's verdict.
 */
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
  // The start turn's request after the task tool's result carries the start message; the
  // subagent's carries only its assignment, and stays unanswered.
  for (;;) {
    const turn = await session.nextTurn("the start turn's request after the task call");
    if (JSON.stringify(turn.request.body.messages ?? []).includes(START_MESSAGE_JSON)) {
      turn.reply("Start procedure done.");
      break;
    }
  }
  await session.shows("the start turn's reply", "Start procedure done.");
  // Oh My Pi focuses only a subagent whose session is attached: Enter in the hub before that
  // reaches a running entry with no session ("cannot be revived"). The subagent's own first
  // model request comes from that session, so the case waits for it. It carries the assignment
  // and not the start message, and stays held. Oh My Pi's task-label request also carries the
  // assignment, but it is sent at spawn, before the session is attached (task/executor.ts,
  // task/label.ts), and its system prompt is the label prompt, so it does not count.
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

  // The breadcrumb carries the name Oh My Pi generated for this subagent, which the Subagents
  // panel's row for it (`  └─ ⟳ StuckCobra Reply with done.`) holds as the last token before the
  // assignment; the spinner frame before the name changes, so the row is not matched on it.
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

// The same refused re-claim, with a `task` subagent's view focused when the `/new` starts. Oh My
// Pi's `/new` then returns to the main session before it resets the transcript (command-
// controller.ts `#runNewSessionFlow` in the pinned build), and that return's replay can yield to
// the event loop (session-focus-controller.ts `#attach`), so a notice from a timer could land
// before the reset. The re-claim's outcome goes to the extension widget, which neither the return
// nor the reset takes down. A focused view refuses a typed `/new` (input-controller.ts: only
// /btw, /export, /jobs and /usage run there), so the case binds the host's `app.session.new`,
// which has no default key, to alt+n, whose handler runs the `/new` flow from any view. The
// subagent's own request is held, so it is still running when its view is focused (alt+a opens
// the agent hub, Enter focuses the selected agent).
// Oh My Pi 18.16.0 no longer posts the `Viewing agent …` status its predecessor did, because "the
// status line and Tern's composer already show which agent is in view", so the case reads the
// focused view from the status line's own breadcrumb, which carries the name Oh My Pi generated
// for this subagent, and checks that breadcrumb is absent before the hub is opened.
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

// The start command's claim sends the start message, then claims the role and subscribes to the
// controller topic, so a card the listener forwards on the role's lane and a notice on the topic,
// as a daemon of an earlier release posts it, reach the session while the start turn runs. The
// stand-in holds the registration that follows the topic's subscription, which the claim awaits,
// and the start turn's model request, until both have reached the session. The start turn's request
// carries neither; each reaches the model in a request after it, behind the start message.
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

    // Every later request is answered, in order, until the session settles on the last reply with
    // both having reached the model.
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

/** What the daemon-launched controller's start left, each part read where the case reads it: what
 * the case asserts on, and all it asserts on. */
interface DaemonStartCard {
  /** The summary of the card the case sent while the controller's ready was held. */
  readonly cardSummary: string;
  /** How many Messages requests the stand-in had taken once the card and its repeat had reached
   * the session, before its ready was released. */
  readonly turnsBeforeReady: number;
  /** Whether the session was streaming at the second `get_state` after the ready. */
  readonly streamingBeforeStart: boolean;
  /** How many Messages requests the stand-in had taken right after that `get_state`, before the
   * start prompt went. */
  readonly turnsBeforeStart: number;
  /** The first model request. */
  readonly start: Request;
  /** The startup wake's model request. */
  readonly wake: Request;
  /** How many Messages requests the stand-in had taken once the session settled after the wake's
   * turn. */
  readonly turns: number;
}

/**
 * The whole action of the case: starts the daemon's controller with its ready held, takes the
 * role's claim, sends a card and its repeat over `nats` and counts the requests, releases the
 * ready, reads `get_state` twice and counts the requests, delivers the start prompt, takes and
 * answers the first request and the wake's, waits for the session to settle, and counts the
 * requests. It asserts nothing.
 */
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

// A peer's message can arrive just after the role claim, while the controller still waits for the
// daemon to deliver its start prompt. It reaches the session as a follow-up that starts no turn:
// the start prompt is the first turn, whose request carries the card before the start message,
// and the card's wake waits for the start turn and runs after it.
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

// The row's subject is the turn after a stuck tool's deadline, not the cold pane start before it:
// the start runs under the file's cold-pane guard, as every other daemon-controller row's does,
// and once the pane is ready the turn has STUCK_TURN_GUARD_MS of its own (restartRowGuard), so a
// slow start on a loaded machine no longer eats into it, and a turn that does not continue still
// fails within it.
const STUCK_TURN_GUARD_MS = 25_000;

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
