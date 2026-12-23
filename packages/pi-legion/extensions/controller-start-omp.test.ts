import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import { controllerToken, LISTENER_CALL_ATTEMPTS, ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import {
  deleteRelayCapturingStreams,
  newestMessage,
  ompNatsGuard,
  type RelayConnection,
  relayFirstAnswers,
  sendRelayFrame,
} from "@legion/pi-shared/test/omp-harness";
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
  settledOn,
  ToolListSchema,
  WAKE_ONE,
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

async function submit(session: ControllerSession, text: string): Promise<void> {
  session.terminal.write(text);
  await session.shows("the input in the composer", text);
  session.terminal.write("\r");
}

test.skipIf(skip)(
  "the terminal controller claims without a turn and the operator starts the first turn",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let registered = 0;
    const capabilities: unknown[] = [];
    const claimed = Promise.withResolvers<void>();
    const session = await startController({
      onRoleClaim: () => claimed.resolve(),
      listener: (url, body) => {
        if (url.pathname === "/v1/interests/subscribe") capabilities.push(body.capabilities);
        if (url.pathname === "/v1/roles/set") registered += 1;
        return undefined;
      },
    });
    await settled("the terminal controller's role claim", claimed.promise);
    expect(registered).toBe(1);
    expect(capabilities[0]).toContain("no-secret-request-wake");
    expect(capabilities[0]).toContain("aside");
    await submit(session, START_COMMAND);
    await session.shows(
      "the repeated command's no-op notice",
      "the controller claim already succeeded"
    );
    expect(registered).toBe(1);
    expect(session.turns).toHaveLength(0);

    const typed = `FIRST-${randomUUID().slice(0, 8)}`;
    await submit(session, typed);
    const first = await session.nextTurn("the operator's first model request");
    expect(newestMessage(first.request.body)).toContain(typed);
    expect(ToolListSchema.parse(first.request.body).tools.map(({ name }) => name)).toContain("ask");
    await session.shows("the operator's input while the request is held", typed, BUSY);
    first.reply("First input answered.");
    await settledOn(session, "First input answered.");

    await session.transcriptWhole();
    expect((await session.transcriptLines()).some((line) => line.includes(START_COMMAND))).toBe(
      false
    );
    const users = (await session.messages()).filter(({ message }) => message.role === "user");
    expect(users).toHaveLength(1);
    expect(JSON.stringify(users[0])).toContain(typed);
    expect(conversation(first.request)).not.toContain(START_COMMAND);
    expect(session.turns).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "the operator can steer a turn started by their first input",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const session = await startController({ waitForInputReady: true });
    const input = `FIRST-${randomUUID().slice(0, 8)}`;
    await submit(session, input);
    const first = await session.nextTurn("the first input's model request");
    expect(newestMessage(first.request.body)).toContain(input);
    await session.shows("the busy row while the first request is held", input, BUSY);
    const typed = `TYPED-${randomUUID().slice(0, 8)}`;
    session.terminal.write(typed);
    // Enter only once the composer holds the text, so the keystrokes reach the TUI as typing.
    await session.shows("the typed text in the composer", typed);
    session.terminal.write("\r");
    await session.shows("the typed text queued as a steer", "Steering", `1. ${typed}`);
    expect(session.turns.length).toBe(1);

    first.reply("First input answered.");
    const next = await session.nextTurn("the typed message's model request");
    const held = conversation(next.request);
    const firstAt = held.indexOf(input);
    expect(firstAt).toBeGreaterThanOrEqual(0);
    expect(held.indexOf(typed)).toBeGreaterThan(firstAt);
    expect(newestMessage(next.request.body)).toContain(typed);
    next.reply("Typed message answered.");
    await settledOn(session, "Typed message answered.");
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "Esc interrupts the operator's first turn without starting another",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const claimed = Promise.withResolvers<void>();
    const session = await startController({ onRoleClaim: () => claimed.resolve() });
    await settled("the terminal controller's role claim", claimed.promise);
    const input = `FIRST-${randomUUID().slice(0, 8)}`;
    await submit(session, input);
    const first = await session.nextTurn("the first input's model request");
    expect(newestMessage(first.request.body)).toContain(input);
    await session.shows("the busy row while the first request is held", input, BUSY);
    // A lone ESC byte is the Esc key. Oh My Pi aborts the held request's connection itself; the
    // stand-in answers it at cleanup.
    session.terminal.write("\x1b");
    const noRequestAfterAbort = (): void => {
      const extra = session.turns[1];
      if (extra !== undefined) {
        throw new Error(
          `a model request came before the probe, on ${newestMessage(extra.request.body)}`
        );
      }
    };
    await session.until("the interrupted turn's assistant entry", async () => {
      noRequestAfterAbort();
      return (await session.messages()).find(
        ({ message }) =>
          message.role === "assistant" &&
          message.stopReason === "aborted" &&
          message.errorMessage === "Interrupted by user"
      );
    });
    await session.until("the busy row to leave the screen", () => {
      noRequestAfterAbort();
      return session.terminal.screen().includes(BUSY) ? undefined : true;
    });
    // The proposition is that the interrupted session starts no further turn, and a host that
    // does nothing emits no signal to await.
    await span(
      3_000,
      "a turn the host does not start leaves no state to read, and no later action marks a moment it would have come by: only a quiet window with no Messages request shows the absence"
    );
    expect(session.turns.length).toBe(1);

    // A turn the host starts after that window is caught by the operator's own message, typed
    // once the window has passed, as the RPC abort row's probe does: such a turn would be the
    // second Messages request, ahead of the probe's, or a third once the probe's turn has settled.
    const probe = `PROBE-${randomUUID().slice(0, 8)}`;
    session.terminal.write(probe);
    // Enter only once the composer holds the text, so the keystrokes reach the TUI as typing.
    await session.shows("the probe in the composer", probe);
    session.terminal.write("\r");
    const next = await session.nextTurn("the probe's model request");
    expect(newestMessage(next.request.body)).toContain(probe);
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
    expect(session.turns).toHaveLength(2);
  },
  COLD_PANE_GUARD_MS
);

// A refused terminal claim warns on screen without taking the operator's first turn.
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
    // Enter only once the composer holds the text, so the keystrokes reach the TUI as typing.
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

// A claim the listener answers 503 wrote nothing, and a person's claim makes it again after a
// growing wait, each wait on screen with its attempt, until a counted number of tries: then the
// command fails with the listener's answer where the person reads it. The listener answers 503
// to each transport attempt of a claim (LISTENER_CALL_ATTEMPTS), so one claim costs that many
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
  },
  COLD_PANE_GUARD_MS
);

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

// A `/new` typed while the start command's claim is in flight stops that claim at its
// registration. The re-claim must reach only the new session, and its notice must survive
// /new clearing the terminal. Envoy's session-switch handler sees the new ID first, letting
// the test release the daemon's held registration only after the session has changed.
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
    await session.shows(
      "the hand-over notice on screen after the /new's reset",
      "New session started",
      "the session changed while the controller claim ran"
    );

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
  },
  COLD_PANE_GUARD_MS
);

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
    const first = await session.nextTurn("the operator's model request");
    expect(newestMessage(first.request.body)).toContain(input);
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
    // Oh My Pi focuses only a subagent whose session is attached: Enter in the hub before that
    // reaches a running entry with no session ("cannot be revived"). The subagent's own first
    // model request comes from that session and stays held. The task-label request also carries
    // the assignment but is sent at spawn, before the session is attached (task/executor.ts,
    // task/label.ts), and its system prompt is the label prompt, so it does not count.
    await session.until("the subagent's own first model request", () =>
      session.turns.some((turn) => {
        const messages = JSON.stringify(turn.request.body.messages ?? []);
        const system = JSON.stringify(turn.request.body.system ?? null);
        return (
          messages.includes("Reply with done.") &&
          !messages.includes(input) &&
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
      "New session started",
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
    const capabilities: unknown[] = [];
    const session = await startDaemonController({
      ready,
      listener: (url, body) => {
        if (url.pathname === "/v1/interests/subscribe") capabilities.push(body.capabilities);
        return undefined;
      },
    });
    await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
    expect(capabilities[0]).toContain("no-secret-request-wake");
    expect(capabilities[0]).toContain("aside");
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
  },
  COLD_PANE_GUARD_MS
);

// The host drains a card received at startup without a daemon prompt to start a turn for it.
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
    expect(ToolListSchema.parse(wake.request.body).tools.map(({ name }) => name)).not.toContain(
      "ask"
    );
    expect(conversation(wake.request)).toContain(card.summary);
    expect(conversation(wake.request)).toContain(WAKE_ONE);
    wake.reply("Read the startup card.");
    await session.until("the session to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );
    expect(session.turns).toHaveLength(1);
    const delivered = (await session.transcriptLines()).filter(
      (line) => line.includes('"custom_message"') && line.includes(card.summary)
    );
    expect(delivered).toHaveLength(1);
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
