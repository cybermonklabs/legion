import { afterEach, expect, test } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import {
  LISTENER_CALL_ATTEMPTS,
  LISTENER_CALL_TIMEOUT_MS,
  type SessionAnswer,
} from "@legion/contracts";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { SESSION_ANSWERS_MARKER } from "@legion/envoy-client/session-answers";
import {
  type Block,
  type Cleanup,
  call,
  deleteRelayCapturingStreams,
  deliveryFor,
  isSummarization,
  messageStream,
  newestMessage,
  ompNatsGuard,
  ompRoot,
  ownMessages,
  type Request,
  sendRelayFrame,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled, timeLeft, until as waitUntil } from "@legion/test-fixtures/wait";
import { connect, createInbox, headers, type NatsConnection, StringCodec } from "nats";
import { z } from "zod";
import { readCardLines } from "../test/card-entries";

// How an Envoy card and a person's Send reach the real Oh My Pi (extensions/envoy.ts's card send,
// and src/card-wake.ts's delivery choice and its wake for a card the host folds): both come over a
// real NATS server on the one path a session receives on, its own consumer's relay subject
// (`notifications.envoy.deliver.<session id>`, INFRA-771), each frame carrying the subject the
// stream stored the message on — a role lane the listener forwarded to the session's agent
// subject, and Dispatch's delivery frame, which the session accepts through the stand-in. What
// reached the model is read off the requests the binary sends the stand-in gateway, each held
// until the test answers it.
// LEGION_TEST_OMP names the binary, as in dispatch-first-omp.test.ts, and LEGION_TEST_NATS_URL a
// NATS server for the frames: core NATS alone, a server started without JetStream, since the
// stand-in listener relays every frame itself (`sendRelayFrame`) and no case reads a stream. A run
// without both skips, except on GitHub Actions, where the pi-envoy job supplies both
// (`ompNatsGuard`).
const { skip, setup } = ompNatsGuard();
/** The Dispatch token the session is handed. */
const DISPATCH_TOKEN = fixtureSecret("dsp");

/** What the wake (src/card-wake.ts, `CardWake`) says, in its one- and many-card forms. */
const WAKE_TEXT = /Envoy messages? above arrived with no turn to read (it|them)/;

/** The one stream the stand-in listener answers a consumer registration with, and stamps every
 *  relay frame it publishes with: one stream for the run, so no frame reports a replaced one. */
const RELAY_STREAM = "card-delivery-stream";

/** One answer the test holds: what `Promise.withResolvers` returns, named here because the
 *  package's `lib` (ES2023) has no `PromiseWithResolvers`. */
interface HeldAnswer<T> {
  readonly promise: Promise<T>;
  resolve(value: T): void;
  reject(reason?: unknown): void;
}

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

/** A Messages request's conversation, as one string to find texts and their order in. */
function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

function text(reply: string): Block {
  return { type: "text", text: reply };
}

/**
 * A role-lane card as the listener forwards it to the role holder's agent subject, which is the
 * subject its frame carries: the envelope keeps the role topic, and the session is not the one
 * the forward is answered to, since it counts as delivered once the stream stored it. Its key is
 * minted per label as envoy.test.ts's `forwardedRoleEnvelope` builds it.
 */
function forwardedRoleEnvelope(summary: string, label: string): string {
  const minted = createHash("sha256").update(label).digest("hex").slice(0, 32);
  return JSON.stringify({
    event_id: `evt-${label}`,
    source: "envoy",
    source_event_id: `source-${label}`,
    topic: "notifications.role.card-delivery",
    dedupe_key: `envoy.role.forward.publish.${minted}`,
    issued_at: Date.now(),
    payload_summary: summary,
    trace_id: `trace-${label}`,
  });
}

/**
 * A person's message targeted at session `sid`, as the listener hands the session its delivery
 * frame (envoy.test.ts's `directDispatchEnvelope`): the person as the event's actor, attempt 1 in
 * `mode`. With no `issueKey` it is a direct Send from Dispatch's Agents page, which the session
 * takes as the user's own turn; with one it is a message on that issue, which no session takes
 * as a turn (`acceptUserTurn` takes a direct message alone), so the session shows it as a card.
 */
function dispatchMessageEnvelope(
  sid: string,
  messageID: string,
  body: string,
  label: string,
  mode: "btw" | "steer",
  issueKey: string | null = null
): string {
  const actor = { id: "alice", kind: "user" };
  const kind = issueKey === null ? "send" : "message";
  return JSON.stringify({
    dedupe_key: `${kind}-${label}`,
    event_id: `dispatch-${kind}-${label}`,
    issued_at: Date.now(),
    payload: JSON.stringify({
      event: {
        actor,
        issue_key: issueKey,
        payload: {
          author: actor,
          body,
          created_at: "2026-10-26T00:00:00Z",
          deliveries: [],
          id: messageID,
          in_reply_to: null,
          issue_key: issueKey,
          target: `session:${sid}`,
        },
        type: "message.created",
      },
      delivery: { attempt: 1, mode },
    }),
    payload_summary: body,
    source: "dispatch",
    source_event_id: "1",
    topic: `notifications.agent.${sid}`,
    trace_id: `${kind}-${label}`,
  });
}

/** The issue a case's message on an issue, and its comment, are on. */
const ISSUE = { key: "CARD-1", title: "The card delivery work" } as const;

/** A person's message a case names before Dispatch lists it or its frame reaches the session:
 *  its Dispatch id, and its body, a marker no other text of the case holds. */
interface PersonMessage {
  readonly id: string;
  readonly body: string;
}

/** A new person's message whose body is `<kind>-<label>-<8 hex>`. */
function personMessage(kind: string, label: string): PersonMessage {
  return { id: randomUUID(), body: `${kind}-${label}-${randomUUID().slice(0, 8)}` };
}

const MINUTE = 60_000;

/** A person's comment on ISSUE, written `minutesAgo` minutes ago, as Dispatch lists it for a
 *  session the issue reaches (`commented_on_an_issue`; `place` in
 *  packages/envoy/internal/dispatch/sessionanswers/sessionanswers.go): an item that is no
 *  person's message to the session, which every list keeps. Its text is a marker of its own. */
function commentItem(minutesAgo: number): SessionAnswer {
  const id = randomUUID();
  return {
    kind: "comment",
    relation: "commented_on_an_issue",
    id,
    at: new Date(Date.now() - minutesAgo * MINUTE).toISOString(),
    author: { kind: "user", id: "bob" },
    text: `COMMENT-${randomUUID().slice(0, 8)}: the queue needs an index.`,
    owner: { issue: { key: ISSUE.key, title: ISSUE.title } },
    ref: `dispatch://${ISSUE.key}/comment/${id}`,
    href: `/issues/${ISSUE.key}/comments/${id}`,
  };
}

/** A message in Dispatch's answers response. `onIssue` gives it an issue owner and address;
 *  otherwise it links to the session's conversation. `targeted` marks a message addressed to
 *  the session; an ordinary issue message has no such field, as on older Dispatch builds. */
function messageItem(
  sid: string,
  message: PersonMessage,
  minutesAgo: number,
  options: { readonly onIssue?: boolean; readonly targeted?: true }
): SessionAnswer & { readonly targeted?: true } {
  return {
    kind: "message",
    relation: "sent_you_a_message",
    id: message.id,
    at: new Date(Date.now() - minutesAgo * MINUTE).toISOString(),
    author: { kind: "user", id: "alice" },
    text: message.body,
    ...(options.targeted === true ? { targeted: true as const } : {}),
    ...(options.onIssue
      ? {
          owner: { issue: { key: ISSUE.key, title: ISSUE.title } },
          ref: `dispatch://${ISSUE.key}/message/${message.id}`,
          href: `/issues/${ISSUE.key}/messages/${message.id}`,
        }
      : { owner: null, ref: null, href: `/agents/${encodeURIComponent(sid)}/live` }),
  };
}

/** The texts of a request message: its string content, or each of its text blocks. */
function textsOf(message: unknown): string[] {
  if (typeof message !== "object" || message === null || !("content" in message)) return [];
  const { content } = message;
  if (typeof content === "string") return [content];
  return (Array.isArray(content) ? content : []).flatMap((block: unknown) =>
    typeof block === "object" && block !== null && "text" in block && typeof block.text === "string"
      ? [block.text]
      : []
  );
}

/** Whether a request message is a list of what people wrote to the session: a user message whose
 *  first text starts with SESSION_ANSWERS_MARKER. */
function isAnswersList(message: unknown): boolean {
  return (
    typeof message === "object" &&
    message !== null &&
    "role" in message &&
    message.role === "user" &&
    textsOf(message)[0]?.startsWith(SESSION_ANSWERS_MARKER) === true
  );
}

/** The lists of what people wrote that a Messages request carries, oldest first, each its texts
 *  joined, read from the request's own messages (`ownMessages`). */
function answersLists(request: Request): string[] {
  return ownMessages(request.body)
    .filter(isAnswersList)
    .map((message) => textsOf(message).join("\n"));
}

/** A Messages request's new input: its own messages after its last reply (`role: "assistant"`),
 *  or all of them where it has none, but its lists of what people wrote, as one string. */
function newInput(request: Request): string {
  const messages = ownMessages(request.body);
  const reply = messages.findLastIndex(
    (message) =>
      typeof message === "object" &&
      message !== null &&
      "role" in message &&
      message.role === "assistant"
  );
  return JSON.stringify(messages.slice(reply + 1).filter((message) => !isAnswersList(message)));
}

/**
 * Checks that the request carries at least one list and every list holds all `kept` texts.
 * No list may hold an `absent` body, which `why` describes. A failure names the request,
 * counted from 1, and includes the list text around each unexpected body.
 */
function expectLists(
  turn: Turn,
  kept: readonly string[],
  absent: readonly string[] = [],
  why = ""
): void {
  const request = `the session's request ${turn.index + 1}`;
  const lists = answersLists(turn.request);
  expect(lists.length, `${request} carries no list of what people wrote`).toBeGreaterThan(0);
  for (const list of lists) {
    for (const text of kept) {
      expect(list, `a list of ${request} lost a preserved item`).toContain(text);
    }
  }
  const holding = absent.flatMap((marker) =>
    lists.flatMap((list) => {
      const at = list.indexOf(marker);
      return at === -1 ? [] : [list.slice(Math.max(0, at - 240), at + marker.length + 80)];
    })
  );
  expect(holding, `${request}: a list holds ${why}`).toEqual([]);
}

/** One Messages request the stand-in holds until the test answers it. */
interface Turn {
  readonly request: Request;
  /** Its position among every Messages request the session sent, from 0. */
  readonly index: number;
  /** Answers it with `blocks`, reporting `inputTokens` of input usage. */
  reply(blocks: readonly Block[], inputTokens?: number): void;
}

/** The fields of `get_state`'s answer (the pin's `RpcSessionState`) the cases read. */
const RpcStateSchema = z.object({
  isSettled: z.boolean(),
  sessionFile: z.string().optional(),
  queuedMessages: z.object({ steering: z.array(z.string()) }),
});

/** A running session with pi-envoy, a real NATS connection to it, and what it sent the stand-in. */
interface CardSession {
  readonly root: string;
  /** The session id the session registered with the listener, which its frames are relayed to. */
  readonly sid: string;
  /** Every Messages request so far, in arrival order. */
  readonly turns: readonly Turn[];
  /** Every RPC frame so far, in order. */
  readonly frames: readonly object[];
  /** The next Messages request after the ones already taken, once it arrives. */
  nextTurn(what: string): Promise<Turn>;
  /** Publishes a card and resolves once the session's subscription has taken its frame. */
  card(label: string): Promise<string>;
  /** Publishes a person's Send, `message` or one minted from `label`, and resolves with its body
   *  once the session asked Dispatch to accept it. */
  send(label: string, message?: PersonMessage): Promise<string>;
  /** Publishes `message` as a person's message on ISSUE targeted at the session, in `steer`, and
   *  resolves once the session's subscription has taken its frame: the session shows it as a
   *  card. */
  issueMessage(label: string, message: PersonMessage): Promise<void>;
  /** Makes Dispatch's answers route list `items`, newest first, from the next read on; it lists
   *  none until a case calls this. */
  listAnswers(items: readonly SessionAnswer[]): void;
  /**
   * Relays one late BTW to the session as the listener relays a session's consumer, and resolves
   * with the body it carries once the session has answered the frame `done`: the card is written.
   */
  lateBtw(label: string): Promise<string>;
  /** Sends one RPC command and resolves with its response frame. */
  command(command: Record<string, unknown>): Promise<Record<string, unknown>>;
  state(): Promise<z.infer<typeof RpcStateSchema>>;
  /** Resolves once `get_state` reports the session settled. */
  settled(): Promise<void>;
  /** The session file's `envoy-message` custom messages, as raw JSON lines, read once that file
   * ends on a finished line, so an exact count of them is not one short (`readCardLines`). */
  cardEntries(): Promise<string[]>;
  /** Polls `probe` until it returns a value, failing at the deadline or when omp exits. */
  until<T>(what: string, probe: () => T | undefined | Promise<T | undefined>): Promise<T>;
  /** Answers every registration a session started with `holdStartup` holds; a no-op otherwise. */
  releaseStartup(): void;
  /** How a startup held by `holdStartup` ended, once it has: the first of the row's release, the
   *  client giving up its whole registration call, or a model turn reaching the stand-in while
   *  the hold stands. undefined while the startup is held, and for a session not started so. */
  startupEnded(): string | undefined;
  /** Resolves once the open-asks read a session started with `holdSetup` holds has reached the
   *  stand-in: the host is setting the prompt up, inside `before_agent_start`. */
  setupHeld(): Promise<void>;
  /** Answers the open-asks read a session started with `holdSetup` holds; a no-op otherwise. */
  releaseSetup(): void;
}

/** Polls `probe` until it returns a value, failing on `what` at the row's deadline or as soon as
 *  omp exits. What the cases wait on (a request reaching the stand-in, a file, the host's state)
 *  has no event the test can await, so it is polled. */
async function until<T>(
  what: string,
  probe: () => T | undefined | Promise<T | undefined>,
  closed: { readonly error?: unknown }
): Promise<T> {
  const { value } = await waitUntil(what, async () => {
    if (closed.error !== undefined) throw closed.error;
    const read = await probe();
    return read === undefined ? undefined : { value: read };
  });
  return value;
}

/**
 * Starts the real Oh My Pi in RPC mode with only envoy.ts loaded, against one stand-in that is the
 * model gateway, the Envoy listener and Dispatch, and the NATS server `setup` names. `config` lines
 * go into the profile's config.yml. Resolves once the session has registered its id with the
 * listener and the test holds a NATS connection. With `holdStartup` the stand-in holds its answer
 * to every registration until `releaseStartup`: envoy.ts's `session_start` awaits the first
 * (`reconcileNow` registers once the relay subject is open), so the host is still inside its
 * startup, before it starts any extension send; on the pinned build it reads RPC input then and
 * answers a command that starts no turn, and holds one that starts a turn until startup is over
 * (`rpc-mode.ts` `waitsForStartup`). The registration is one listener call, which the client
 * gives up after LISTENER_CALL_ATTEMPTS attempts of LISTENER_CALL_TIMEOUT_MS each, and the pass
 * does not send it again, so a held startup lasts until the row's release or about 10.25 s,
 * whichever comes first, or less where the host's 30 s session_start cap comes first
 * (`startupEnded` names which). The pass's own deadline is set to the row's time left, so it is
 * never the bound. With `holdSetup` it holds
 */
async function startSession(
  options: {
    readonly config?: readonly string[];
    readonly holdStartup?: boolean;
    readonly holdSetup?: boolean;
  } = {}
): Promise<CardSession> {
  const { config = [], holdStartup = false, holdSetup = false } = options;
  const { binary, nats } = setup();
  const { root, home, workspace, sessions } = await ompRoot(binary, "card-delivery-omp-", cleanup);

  const startupHold = holdStartup ? Promise.withResolvers<void>() : undefined;
  let startupEnd: string | undefined;
  const endStartup = (how: string): void => {
    if (startupHold !== undefined) startupEnd ??= how;
  };
  const releaseStartup = (): void => {
    endStartup("the row released it");
    startupHold?.resolve();
  };
  /** The held registration's attempts the client has given up. */
  let abandonedAttempts = 0;
  let setupHold = holdSetup ? Promise.withResolvers<void>() : undefined;
  const releaseSetup = setupHold?.resolve ?? (() => undefined);
  const turns: Turn[] = [];
  /** What the answers route lists, newest first (`listAnswers`): nothing unless a case says. */
  let answerItems: readonly SessionAnswer[] = [];
  const { requests, base } = serveStandin(cleanup, async (url, body, request) => {
    if (url.pathname === "/anthropic/v1/messages") {
      endStartup(
        "a model turn reached the stand-in while it still held the startup's registration: a " +
          "turn started inside the host's startup, or the host ended its startup at its " +
          "session_start cap (EXTENSION_HANDLER_TIMEOUT_MS, 30 s, Oh My Pi runner.ts:153)"
      );
      const index = turns.length;
      const answer = Promise.withResolvers<string>();
      turns.push({
        request: { path: url.pathname, body },
        index,
        reply: (blocks, inputTokens) =>
          answer.resolve(messageStream(blocks, `msg_${index}`, inputTokens)),
      });
      return new Response(await answer.promise, {
        headers: { "content-type": "text/event-stream" },
      });
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    // An unavailable open-asks read arms no run-end self-check, so every Messages request is a
    // turn of the conversation or a compaction's summary call. A held setup holds the first read.
    if (url.pathname === "/api/v1/asks/open") {
      if (setupHold !== undefined) {
        const held = setupHold.promise;
        setupHold = undefined;
        await held;
      }
      return new Response("unavailable", { status: 503 });
    }
    // The answers route, as Dispatch answers it: the items the case lists, and none unless it
    // lists some, so a request of a case that lists none carries no list, and its last message is
    // what started the turn.
    const answers = /^\/api\/v1\/agents\/([^/]+)\/answers$/.exec(url.pathname);
    if (answers !== null) {
      return Response.json({
        session_id: decodeURIComponent(answers[1] ?? ""),
        since: new Date(Date.now() - 72 * 60 * MINUTE).toISOString(),
        total: answerItems.length,
        items: answerItems,
      });
    }
    const accept = url.pathname.match(/^\/api\/v1\/messages\/([^/]+)\/deliveries\/(\d+)\/accept$/);
    if (accept !== null) {
      const messageID = accept[1] as string;
      return Response.json({
        message_id: messageID,
        body: sends.get(messageID) ?? "",
        delivery: "steer",
        accepted_as: "user_turn",
        attempt: Number(accept[2]),
      });
    }
    if (/^\/api\/v1\/messages\/[^/]+\/deliveries\/\d+\/reply$/.test(url.pathname)) {
      return Response.json({}, { status: 201 });
    }
    // The Envoy listener: registration and any read answer with an interest. A held startup
    // holds every registration until the row releases it, and notes each attempt the client gives
    // up: the second ends the client's registration call, so `session_start` returns.
    const id = typeof body.session_id === "string" ? body.session_id : "";
    const interest = { session_id: id, machine_id: "card-delivery-machine", dir: workspace };
    if (url.pathname === "/v1/interests/subscribe") {
      if (startupHold !== undefined && startupEnd === undefined) {
        request.signal.addEventListener("abort", () => {
          abandonedAttempts += 1;
          if (abandonedAttempts >= LISTENER_CALL_ATTEMPTS) {
            endStartup(
              `the client gave up its registration call, all ${LISTENER_CALL_ATTEMPTS} of its ` +
                `attempts of ${LISTENER_CALL_TIMEOUT_MS} ms (LISTENER_CALL_ATTEMPTS and ` +
                "LISTENER_CALL_TIMEOUT_MS, contracts/src/envoy-session.ts), so session_start " +
                "returned"
            );
          }
        });
        await startupHold.promise;
      }
      // Every registration the listener accepts is answered the consumer it gave the session,
      // and one it can give none is refused (INFRA-771): a session receives only what its own
      // consumer holds, and the plugin fails a registration answered no delivery.
      return Response.json({
        ...interest,
        topics: [],
        ...deliveryFor(url.pathname, body, id),
      });
    }
    return Response.json({ ...interest, topics: [] });
  });
  // A request still held at the end (an aborted one, a held registration or open-asks read) is
  // answered, so the server stops at once.
  cleanup.push(async () => {
    releaseStartup();
    releaseSetup();
    for (const turn of turns) turn.reply([text("Case over.")]);
  });
  /** The body each published Send's message id carries, which the accept answers with. */
  const sends = new Map<string, string>();
  await writeStandinProfile(home, base, config);

  const frames: object[] = [];
  const responses = new Map<string, HeldAnswer<Record<string, unknown>>>();
  const closed: { error?: unknown } = {};
  const rpc = spawnRpc(
    binary,
    {
      extensions: [path.join(import.meta.dir, "envoy.ts")],
      home,
      workspace,
      sessions,
      env: {
        ENVOY_URL: base,
        ENVOY_NATS_URL: nats,
        DISPATCH_URL: base,
        DISPATCH_TOKEN,
        // A held startup's registration pass gets the row's time left as its deadline, so the
        // pass never ends the hold, only the bounds `startupEnded` names.
        ...(holdStartup ? { ENVOY_PASS_DEADLINE_MS: String(Math.floor(timeLeft())) } : {}),
      },
      onFrame: (frame) => {
        frames.push(frame);
        if ("type" in frame && frame.type === "response" && "id" in frame) {
          const waiting = responses.get(String(frame.id));
          waiting?.resolve(frame as Record<string, unknown>);
        }
      },
    },
    cleanup
  );
  rpc.closed.catch((error: unknown) => {
    closed.error = error;
  });
  // Whether the pane may still be appending to its session file, which decides whether a read of
  // that file withholds a last line with no newline yet (`cardEntries`).
  let running = true;
  void rpc.exited.then(() => {
    running = false;
  });

  const sid = await until(
    "the session's registration with the listener",
    () => {
      const subscribe = requests.find((request) => request.path === "/v1/interests/subscribe");
      const id = subscribe?.body.session_id;
      return typeof id === "string" && id !== "" ? id : undefined;
    },
    closed
  );
  const connection: NatsConnection = await connect({ servers: nats });
  cleanup.push(() => connection.close());
  // No stream another suite left on this server may answer the frames
  // (`deleteRelayCapturingStreams`).
  await deleteRelayCapturingStreams(connection);
  const codec = StringCodec();
  // The subject the stream stored a message on, which every frame carries: the session's own
  // inbox, where the listener's role lane forwards a role card and Dispatch addresses a Send. A
  // session always follows it, so no frame of a case is dropped by the follow filter.
  const stored = `notifications.agent.${sid}`;

  // Sends one frame as the listener's relay sends it (`sendRelayFrame`), under the sequence
  // after the last: one stream for the whole case. A run whose binary died fails the wait at
  // once rather than at the frame's own deadline. The sends end at the row's deadline, as every
  // other wait of the row does, rather than a fixed span after they start (the helper's own
  // default); `timeLeft()` reads a fraction of a millisecond, and the helper's refusal names the
  // bound it kept, so it is floored.
  let streamSeq = 0;
  const relayFrame = async (what: string, envelope: string): Promise<void> => {
    streamSeq += 1;
    const within = Math.floor(timeLeft());
    try {
      await sendRelayFrame({
        connection,
        newHeaders: headers,
        sessionID: sid,
        subject: stored,
        payload: codec.encode(envelope),
        seq: streamSeq,
        withinMs: within,
        stopped: closed,
      });
    } catch (error) {
      throw new Error(
        `${what} failed (its sends were bounded by the row's deadline, ${within} ms after they ` +
          `began): ${String(error)}`
      );
    }
  };

  let taken = 0;
  const session: CardSession = {
    root,
    sid,
    turns,
    frames,
    async nextTurn(what) {
      const turn = await until(what, () => turns[taken], closed);
      taken += 1;
      return turn;
    },
    async card(label) {
      const summary = `CARD-${label}-${randomUUID().slice(0, 8)}`;
      await relayFrame(
        `the session to take card ${label}`,
        forwardedRoleEnvelope(summary, `${label}-${randomUUID()}`)
      );
      return summary;
    },
    async send(label, message = personMessage("SEND", label)) {
      sends.set(message.id, message.body);
      await relayFrame(
        `the session to take Send ${label}`,
        dispatchMessageEnvelope(sid, message.id, message.body, label, "steer")
      );
      await until(
        `Dispatch's accept of Send ${label}`,
        () =>
          requests.some((request) => request.path.includes(`/messages/${message.id}/deliveries/`))
            ? true
            : undefined,
        closed
      );
      return message.body;
    },
    async issueMessage(label, message) {
      await relayFrame(
        `the session to take the message ${label} on ${ISSUE.key}`,
        dispatchMessageEnvelope(sid, message.id, message.body, label, "steer", ISSUE.key)
      );
    },
    listAnswers(items) {
      answerItems = items;
    },
    async lateBtw(label) {
      const body = `BTW-${label}-${randomUUID().slice(0, 8)}`;
      // The relay subject is subscribed before the registration that asks for consumer delivery
      // (envoy.ts's `subscribeRelay`, which confirms the subscription first), so a frame
      // published once such a registration has reached the stand-in has a subscriber.
      await until(
        "the registration that asks for consumer delivery",
        () =>
          requests.some(
            (request) =>
              request.path === "/v1/interests/subscribe" && request.body.delivery !== undefined
          )
            ? true
            : undefined,
        closed
      );
      const frame = headers();
      frame.set(RelayHeader.subject, stored);
      // The next sequence of the one stream this case publishes on, shared with relayFrame, so a
      // late frame never repeats or rewinds a sequence the session's ledger has already read: its
      // lateness is the delivered count below and nothing else.
      streamSeq += 1;
      frame.set(RelayHeader.streamSeq, String(streamSeq));
      frame.set(RelayHeader.streamID, RELAY_STREAM);
      // Delivered before: the frame is late (`ConsumerFrame.late`), which is what makes a BTW an
      // inert card rather than a side turn.
      frame.set(RelayHeader.delivered, "2");
      frame.set(RelayHeader.storedAt, new Date().toISOString());
      // The session answers the frame on its reply subject, one word at a time: `received` as it
      // decodes, then `done` once the card is written.
      const inbox = createInbox();
      const answers = connection.subscribe(inbox);
      const words: string[] = [];
      void (async () => {
        for await (const word of answers) words.push(codec.decode(word.data));
      })();
      connection.publish(
        deliverSubject(sid),
        codec.encode(dispatchMessageEnvelope(sid, randomUUID(), body, label, "btw")),
        { headers: frame, reply: inbox }
      );
      await until(
        `the session's done for the late BTW ${label}`,
        () => (words.includes("done") ? true : undefined),
        closed
      );
      answers.unsubscribe();
      return body;
    },
    async command(command) {
      const id = randomUUID();
      const waiting = Promise.withResolvers<Record<string, unknown>>();
      responses.set(id, waiting);
      rpc.send({ ...command, id });
      const response = await settled(
        `omp's answer to ${String(command.type)}`,
        Promise.race([waiting.promise, rpc.closed])
      );
      if (response.success !== true) {
        throw new Error(`omp refused ${String(command.type)}: ${JSON.stringify(response)}`);
      }
      return response;
    },
    async state() {
      const response = await session.command({ type: "get_state" });
      return RpcStateSchema.parse(response.data);
    },
    async settled() {
      await until(
        "the session to settle",
        async () => ((await session.state()).isSettled ? true : undefined),
        closed
      );
    },
    async cardEntries() {
      // The pane's state is read before the file and never after: a read that caught half a
      // line while the pane then exited would be marked "gone" and parsed, and that parse error
      // would stand in for the real failure, which is that omp exited (dispatch://INFRA-2188).
      const writer = running ? "alive" : "gone";
      const file = (await session.state()).sessionFile;
      if (file === undefined) throw new Error("get_state named no session file");
      return readCardLines(file, writer);
    },
    until: (what, probe) => until(what, probe, closed),
    releaseStartup,
    startupEnded: () => startupEnd,
    async setupHeld() {
      await until(
        "the open-asks read the prompt's setup awaits",
        () => (requests.some((request) => request.path === "/api/v1/asks/open") ? true : undefined),
        closed
      );
    },
    releaseSetup,
  };
  return session;
}

/**
 * Ends a negative check: the session has settled with no Messages request after the `expected`
 * ones, and a probe prompt is the next request, on that prompt. Answers the probe and waits for
 * the session to settle again. Returns the probe's request. A request past the `expected` ones
 * fails it at once, with the message it was started on, since a held request never settles.
 */
async function probe(session: CardSession, expected: number): Promise<Request> {
  await session.until("the session to settle", async () => {
    const extra = session.turns[expected];
    if (extra !== undefined) {
      throw new Error(
        `Messages request ${expected} came before the probe, on ${newestMessage(extra.request.body)}`
      );
    }
    return (await session.state()).isSettled ? true : undefined;
  });
  expect(session.turns.length).toBe(expected);
  const prompt = `PROBE-${randomUUID().slice(0, 8)}`;
  await session.command({ type: "prompt", message: prompt });
  const turn = await session.nextTurn("the probe's model request");
  expect(turn.index).toBe(expected);
  expect(newestMessage(turn.request.body)).toContain(prompt);
  turn.reply([text("Probe answered.")]);
  await session.settled();
  expect(session.turns.length).toBe(expected + 1);
  return turn.request;
}

// A card queued while a turn runs used to be a steer, and the host drains its steering queue one
// message per step, first in first out: five cards ahead of a person's Send held the Send back
// five steps. As asides, the cards wait behind the Send, which reaches the model at the first step
// after it was sent.
test.skipIf(skip)(
  "a person's Send sent after five cards reaches the model at the next step, ahead of all five",
  async () => {
    const session = await startSession();
    await session.command({ type: "prompt", message: "Start case a." });
    const held = await session.nextTurn("the first model request");

    const cards: string[] = [];
    for (let n = 1; n <= 5; n += 1) cards.push(await session.card(`a${n}`));
    const send = await session.send("a");
    await session.until("the Send in the host's steering queue", async () =>
      (await session.state()).queuedMessages.steering.some((chip) => chip.includes(send))
        ? true
        : undefined
    );
    // A tool the host runs to its end: a `bash` call is moved to the background when a message
    // is queued, and its result starts a run of its own.
    held.reply([call("read", { path: "." })]);

    const next = await session.nextTurn("the model request after the held one");
    const firstWithSend = session.turns.find((turn) => conversation(turn.request).includes(send));
    expect(firstWithSend?.index).toBe(held.index + 1);
    const messages = conversation(next.request);
    for (const card of cards) {
      expect(messages).toContain(card);
      expect(messages.indexOf(send)).toBeLessThan(messages.indexOf(card));
    }
    next.reply([text("Read the Send and the cards.")]);

    // Every card was read in a run: none gets a wake.
    const request = await probe(session, next.index + 1);
    expect(conversation(request)).not.toMatch(WAKE_TEXT);
  }
);

/** How an interrupt case holds the run when it interrupts it. */
type Hold = "model request" | "tool call";

/**
 * Interrupts a run with `abort` (the RPC `abort` a Legion daemon sends, or `abort_and_restore_queue`,
 * the TUI's Esc) while `hold` holds it and three cards are queued: the cards are folded into the
 * context with no turn, and the next prompt's request carries them.
 */
async function interruptKeepsCards(
  abort: "abort" | "abort_and_restore_queue",
  hold: Hold
): Promise<void> {
  const session = await startSession();
  await session.command({ type: "prompt", message: `Start case b, ${abort} during a ${hold}.` });
  const first = await session.nextTurn("the first model request");
  if (hold === "tool call") {
    // A real tool that runs until it is killed or released: the started marker says the shell
    // is in its loop, and the release at cleanup ends a shell an abort left behind.
    const started = path.join(session.root, "tool-started");
    const release = path.join(session.root, "tool-release");
    cleanup.push(() => writeFile(release, ""));
    first.reply([
      call("bash", {
        command: `touch '${started}'; while [ ! -e '${release}' ]; do sleep 0.1; done; echo released`,
      }),
    ]);
    await session.until("the blocking tool call to start", async () =>
      (await Bun.file(started).exists()) ? true : undefined
    );
  }
  const requestsBefore = session.turns.length;

  const cards = [await session.card("b1"), await session.card("b2"), await session.card("b3")];
  await session.command({ type: abort });

  // No turn after the interrupt: the cards are folded, and no wake follows them.
  const request = await probe(session, requestsBefore);
  const entries = await session.cardEntries();
  for (const card of cards) {
    expect(entries.filter((entry) => entry.includes(card))).toHaveLength(1);
    expect(conversation(request)).toContain(card);
  }
  expect(conversation(request)).not.toMatch(WAKE_TEXT);
}

for (const abort of ["abort", "abort_and_restore_queue"] as const) {
  for (const hold of ["model request", "tool call"] as const) {
    test.skipIf(skip)(
      `an RPC ${abort} during a held ${hold} keeps the three queued cards, folded with no turn`,
      () => interruptKeepsCards(abort, hold)
    );
  }
}

// An interrupt while the host sets a prompt up leaves extensions no sign (src/card-wake.ts, the
// `setup` marker). The prompt marks the host busy, and its run's `agent_start` comes only after the
// `before_agent_start` handlers, envoy.ts's open-asks read among them, which the stand-in holds
// here. A card sent then is queued as an aside. RPC `abort` cancels the setup with no loop running,
// so no aborted assistant message comes, and abort's `finally` folds the card under the latch the
// abort set (agent-session.ts `#resumeStrandedIrcAsides`): a wake for it would start the turn the
// person stopped. The hold is released after the abort, inside the read's 3 s timeout, which would
// otherwise let the prompt run.
test.skipIf(skip)(
  "an interrupt while a prompt is set up keeps a card sent then folded, with no turn",
  async () => {
    const session = await startSession({ holdSetup: true });
    await session.command({ type: "prompt", message: "Start case e." });
    await session.setupHeld();
    const card = await session.card("e1");
    // The host is busy setting the prompt up, and no run has started.
    expect((await session.state()).isSettled).toBe(false);
    const agentStarted = (): boolean =>
      session.frames.some((frame) => "type" in frame && frame.type === "agent_start");
    expect(agentStarted()).toBe(false);
    await session.command({ type: "abort" });
    session.releaseSetup();

    // No turn after the interrupt: the card is folded, and no wake follows it.
    const request = await probe(session, 0);
    const entries = await session.cardEntries();
    expect(entries.filter((entry) => entry.includes(card))).toHaveLength(1);
    expect(conversation(request)).toContain(card);
    expect(conversation(request)).not.toMatch(WAKE_TEXT);
  }
);

// An aside that reaches the host after the run's last step (here: during the run's automatic
// compaction), while an interrupt since the last user prompt is still in effect, which a
// card-started run does not end. Oh My Pi 18.12.2-sami.20261026 folds it into the context with no
// turn, and pi-envoy's wake gives it one; from v18.12.2-sami.20261027 the host starts that turn
// for the card's `triggerTurn` itself. Either way the card gets one turn.
test.skipIf(skip)(
  "a card that lands during a run's automatic compaction, in a session interrupted earlier, gets a turn",
  async () => {
    const session = await startSession({
      config: [
        "compaction:",
        "  thresholdTokens: 100000",
        "  asyncEnabled: false",
        "  autoContinue: false",
        "  keepRecentTokens: 1",
        "  methodOrder: [soft]",
        "  midTurnEnabled: false",
      ],
    });
    await session.command({ type: "prompt", message: "Start case c." });
    await session.nextTurn("the first model request");
    // The interrupt the host keeps in effect until the next user prompt.
    await session.command({ type: "abort" });
    await session.settled();

    // An idle card gets a turn under the interrupt; its reply reports usage past the threshold.
    // The session got no card while it started, so this one is still in the startup phase
    // (src/card-wake.ts, `CardWake`): it goes into the context with no turn, and its wake
    // starts the turn, as its steer did before.
    const first = await session.card("c1");
    const cardTurn = await session.nextTurn("the turn the idle card's wake started");
    expect(conversation(cardTurn.request)).toContain(first);
    expect(newestMessage(cardTurn.request.body)).toMatch(WAKE_TEXT);
    cardTurn.reply([text("Read the first card.")], 150_000);

    const summary = await session.nextTurn("the automatic compaction's summary request");
    expect(isSummarization(summary.request)).toBe(true);
    const framesBefore = session.frames.length;
    const late = await session.card("c2");
    summary.reply([text("The conversation so far.")]);

    // A compaction can make more than one summary call (a split turn's prefix is summarised on
    // its own); each is answered as it comes, and the first other request is the card's turn.
    let woken = await session.nextTurn("the turn the folded card got");
    while (isSummarization(woken.request)) {
      woken.reply([text("The conversation so far.")]);
      woken = await session.nextTurn("the turn the folded card got");
    }
    expect(conversation(woken.request)).toContain(late);
    const startedBy = newestMessage(woken.request.body);
    expect(WAKE_TEXT.test(startedBy) || startedBy.includes(late)).toBe(true);
    // The card-started run ended with a continuation still owed: the late aside.
    const agentEndsSince = (from: number): object[] =>
      session.frames.slice(from).filter((frame) => "type" in frame && frame.type === "agent_end");
    const continuing = (frame: object): boolean =>
      "isTerminal" in frame && frame.isTerminal === false;
    expect(agentEndsSince(framesBefore).some(continuing)).toBe(true);
    const framesAtWake = session.frames.length;
    woken.reply([text("Read the late card.")]);
    await session.settled();
    expect(agentEndsSince(framesAtWake).some((frame) => !continuing(frame))).toBe(true);
    expect(session.turns.length).toBe(woken.index + 1);
  }
);

// Plan mode is the host's other fold with no turn, and no case here reaches it: the pinned build's
// `/plan` is a TUI-only built-in (a `handleTui` and no `handle` in slash-commands/builtin-modes.ts),
// which RPC's builtin dispatch (`executeAcpBuiltinSlashCommand`) skips, so over RPC the text is an
// ordinary prompt and no RPC surface reaches plan mode. A plan-mode fold reaches pi-envoy as the
// same card `message_end` with no interrupt, so its wake runs the fold path the compaction case
// above proves, and src/card-wake.test.ts's fold cases cover the rules.

/** What of a persisted `envoy-message` entry the hand-over assertions read: the host keeps the
 *  card's `details` (src/card-wake.ts, `EnvoyCardMarker`) on the entry it writes to the file. */
const CardEntrySchema = z.object({
  type: z.literal("custom_message"),
  customType: z.literal("envoy-message"),
  details: z.object({ handOver: z.string() }),
});

// The first idle card of a session that got none while it started is still in the startup phase
// (src/card-wake.ts, `CardWake`): it goes into the context with no turn, and its wake
// starts the turn and ends the phase. An idle card after that starts its turn itself.
//
// The host state pi-envoy read at each hand-over (src/card-wake.ts, `CardHandOver`) survives the
// host's own persistence path: it is in the `details` of the `envoy-message` entry the host
// writes to the session file, which is all a later reading of the stored transcripts has. Both
// states asserted are the only one their host condition can produce. The first card is
// `startup`: `deliveryFor` reads the startup phase still open, the host idle and the mode `rpc`,
// which is that state and nothing else, and the wake's turn proves the phase held. That turn
// ends the phase, so the second card, handed once the host has settled again, is read as idle
// with no run and no prompt being set up: `idle`.
test.skipIf(skip)(
  "a card that reaches an idle session starts a turn, and its hand-over state reaches the file",
  async () => {
    const session = await startSession();
    const first = await session.card("d1");
    const woken = await session.nextTurn("the turn the first idle card's wake started");
    expect(conversation(woken.request)).toContain(first);
    expect(newestMessage(woken.request.body)).toMatch(WAKE_TEXT);
    woken.reply([text("Read the first card.")]);
    await session.settled();

    const card = await session.card("d2");
    const turn = await session.nextTurn("the turn the idle card started");
    expect(newestMessage(turn.request.body)).toContain(card);
    turn.reply([text("Read the card.")]);
    await probe(session, turn.index + 1);

    // Read off the file the host wrote, never the extension's own record of what it handed over.
    const entries = await session.cardEntries();
    const handOver = (label: string): string => {
      const written = entries.filter((entry) => entry.includes(label));
      expect(written).toHaveLength(1);
      return CardEntrySchema.parse(JSON.parse(written[0] as string)).details.handOver;
    };
    expect(handOver(first)).toBe("startup");
    expect(handOver(card)).toBe("idle");
  }
);

// The third hand-over an Envoy card can be given (extensions/envoy.ts, `handCard`): the inert
// card, a steer with `triggerTurn: false`. A BTW is answered on Dispatch and never shown as a
// card that starts a turn, and one whose relay frame is late — delivered before, or stored before
// this connection's epoch began (`ConsumerFrame.late`) — can no longer be answered there: it is
// written to the transcript as one card and nothing more. That is the only path `handCard` hands
// an inert card on, and the state it stamps is `inert` whatever the host is doing, since
// `UnwrittenFrames` holds the card until the host is settled and hands it only then (`hostSettled`).
// What `lateBtw` publishes is a relay frame, so a late BTW reaches the session over its own
// consumer's relay subject, which the stand-in answers every registration with. The state is read
// off the file the host wrote, as the two cases above read theirs: an inert card the host
// persisted without `handOver` would be read, in a later reading of the stored transcripts, as a
// card written before any state was stamped at all.
test.skipIf(skip)(
  "a late BTW is written as an inert card, and its hand-over state reaches the file",
  async () => {
    const session = await startSession();
    // An inert card is handed only to a settled host; one sent before that waits for one.
    await session.settled();
    const btw = await session.lateBtw("i1");

    // The card started no turn of its own: the session's first model request is the probe's. A
    // session that ran no turn has written no file yet, so the probe is also what puts the card
    // the host holds on disk, as it is in every other case that reads the file.
    await probe(session, 0);

    const written = (await session.cardEntries()).filter((entry) => entry.includes(btw));
    expect(written).toHaveLength(1);
    expect(CardEntrySchema.parse(JSON.parse(written[0] as string)).details.handOver).toBe("inert");
  }
);

// Several cards that reach an idle session together. pi-envoy reads `isIdle` when it hands each
// card, and the host checks `isStreaming` only after its own awaits, so the first card starts the
// run and the rest find the session streaming. A card handed as a steer then joins the host's one
// steering queue, which the agent loop releases one message per step: the rest of the cards would
// reach the model one step at a time. As asides, every one is taken at the run's next step. The
// contract checked: every card reaches the model by the run's second request, each once, in the
// order it was sent, each with the time the session got it, and the session file holds each once.
test.skipIf(skip)(
  "cards that reach an idle session together are all read by the second step, each once, in order",
  async () => {
    const session = await startSession();
    // The first idle card of a session that got none while it started is a startup card, which
    // its wake reads; the burst comes after the startup phase.
    const first = await session.card("f0");
    const woken = await session.nextTurn("the turn the first idle card's wake started");
    expect(conversation(woken.request)).toContain(first);
    woken.reply([text("Read the first card.")]);
    await session.settled();

    const labels = ["f1", "f2", "f3", "f4", "f5", "f6"];
    // Every request goes out before any receipt is awaited, in this order on one connection.
    const cards = await Promise.all(labels.map((label) => session.card(label)));
    const started = await session.nextTurn("the turn the burst started");
    // A tool the host runs to its end, so the run takes another step.
    started.reply([call("read", { path: "." })]);
    const next = await session.nextTurn("the run's second model request");

    const messages = conversation(next.request);
    let previous = -1;
    for (const card of cards) {
      expect(messages.split(card)).toHaveLength(2);
      expect(messages.indexOf(card)).toBeGreaterThan(previous);
      previous = messages.indexOf(card);
    }
    // Each card in the request also says when the session got it (src/card-age.ts).
    expect(messages.match(/\\n {2}delivered: /g)?.length ?? 0).toBeGreaterThanOrEqual(
      cards.length + 1
    );
    next.reply([text("Read the burst.")]);
    await probe(session, next.index + 1);
    const entries = await session.cardEntries();
    for (const card of cards) {
      expect(entries.filter((entry) => entry.includes(card))).toHaveLength(1);
    }
  }
);

// A card that reaches pi-envoy while Oh My Pi starts holds none of the host's RPC input. The
// stand-in holds the registration envoy.ts's `session_start` awaits, with the relay subject
// already open (it is opened before the registration that asks for the consumer), so both cards
// reach pi-envoy inside the host's startup. The pinned build (18.18.6-sami.20261209-063202) reads
// RPC input while its startup runs (`rpc-mode.ts` `runRpcMode`): it answers at once a command
// that starts no turn, as `get_state`, holds one that starts a turn or changes the session
// (`waitsForStartup`) until its startup is over, and calls `initializeExtensions` with
// `drainSends: false`, so that startup waits on no extension send. So the `get_state` written
// once both cards are in is answered while the startup is still held. The row reads that from the
// order of events, not a clock: `get_state`'s answer must come before whatever ended the held
// startup, which the stand-in names (`startupEnded`), and a failure says which bound it was: the
// row's own release, the client giving up its registration call (two attempts of 5 s plus the
// delay between them, about 10.25 s), or a turn that reached the model while the registration was
// still held (a turn inside the startup, or the host's 30 s session_start cap). 18.16.0 held every
// RPC command but `set_ask_dialog`, in arrival order, until its startup was over, after
// `initializeExtensions` had returned, and this test then held that the `get_state` written during
// startup went unanswered until the startup was released. On 18.12.2, when this test was written,
// RPC mode also drained every startup send first (`runner.sends.drain()`), so a card's own turn
// there would have held `get_state` and `prompt` back until it ended.
test.skipIf(skip)("a card that arrives while the session starts holds no RPC input", async () => {
  const session = await startSession({ holdStartup: true });
  const cards = [await session.card("s1"), await session.card("s2")];
  // How the startup stood when `get_state`'s answer arrived: read in the turn the answer settles
  // in, before any later event of the stand-in's can run.
  const endedBeforeTheAnswer = await settled(
    "get_state written while the startup is held",
    session.state().then(() => session.startupEnded())
  );
  if (endedBeforeTheAnswer !== undefined) {
    throw new Error(
      `get_state was answered only once the held startup had ended: ${endedBeforeTheAnswer}`
    );
  }
  // The cards wait for the startup: neither has started a turn while it is held. A turn that
  // reached the model first would have ended the hold's reading, so the reading says why.
  expect(session.startupEnded(), "the held startup ended before the row released it").toBe(
    undefined
  );
  expect(session.turns).toHaveLength(0);
  session.releaseStartup();

  // The cards' turn is held at its model request, and the host still answers RPC commands.
  const woken = await session.nextTurn("the turn the startup cards' wake started");
  expect(session.startupEnded(), "what ended the held startup").toBe("the row released it");
  await settled("get_state written while the turn is held", session.state());

  const messages = conversation(woken.request);
  // Both cards were taken before the row released the startup, and a held startup starts no turn
  // before that release, so the wake's turn reads both. One that misses a card started before
  // that card arrived: the host's startup had ended inside the row's hold.
  expect(
    cards.filter((card) => !messages.includes(card)),
    "the startup cards the wake's turn did not read: a turn that misses one started before it " +
      "arrived, so the host's startup ended before the row released it"
  ).toEqual([]);
  expect(newestMessage(woken.request.body)).toMatch(WAKE_TEXT);
  woken.reply([text("Read the startup cards.")]);
  await probe(session, woken.index + 1);
});

// What people wrote to the session (src/session-answers-context.ts) is a list every model request
// carries, and a person's Dispatch message to the session (a Send, an Aside, a message on an issue
// targeted at it) is in it only once the session has taken that message into its conversation: a
// list that held it sooner would tell the model the session already has a message the host still
// holds, or show it beside the turn that brings it. Every other item of the list stays in every
// list. The cases read only what the host sends the model, each list being a user message whose
// first text starts with SESSION_ANSWERS_MARKER.
//
// Oh My Pi's default steering mode is one at a time: the host takes one queued message per step.
// So an RPC steer queued ahead of a person's Send holds the Send back one step: the step after the
// held request takes the steer, the next one the Send, and only the one after that follows the
// session's reply to it. Dispatch lists the Send from its delivery on, so each request reads it.
test.skipIf(skip)(
  "a person's Send that waits in the steering queue is in no request's list before the session takes it, and in the list of the request after",
  async () => {
    const session = await startSession();
    const comment = commentItem(10);
    const reference = personMessage("REFERENCE", "g");
    const ordinary = messageItem(session.sid, reference, 5, { onIssue: true });
    const kept = [comment.text, reference.body];
    session.listAnswers([ordinary, comment]);
    await session.command({ type: "prompt", message: "Start case g." });
    const first = await session.nextTurn("the first model request");
    expectLists(first, kept);

    const steer = `STEER-${randomUUID().slice(0, 8)}`;
    await session.command({ type: "steer", message: steer });
    const send = personMessage("SEND", "g");
    await session.send("g", send);
    session.listAnswers([messageItem(session.sid, send, 0, { targeted: true }), ordinary, comment]);
    await session.until(
      "the steer and the Send, in that order, in the host's steering queue",
      async () => {
        const queued = (await session.state()).queuedMessages.steering;
        const steerAt = queued.findIndex((chip) => chip.includes(steer));
        const sendAt = queued.findIndex((chip) => chip.includes(send.body));
        return steerAt !== -1 && sendAt > steerAt ? true : undefined;
      }
    );
    // A tool the host runs to its end: a `bash` call is moved to the background when a message
    // is queued, and its result starts a run of its own.
    first.reply([call("read", { path: "." })]);

    const second = await session.nextTurn("the request that takes the steer");
    expect(newInput(second.request)).toContain(steer);
    expect(newInput(second.request)).not.toContain(send.body);
    expect(
      (await session.state()).queuedMessages.steering.some((chip) => chip.includes(send.body)),
      "the Send still waits in the steering queue"
    ).toBe(true);
    expectLists(second, kept, [send.body], "the Send, which still waits in the queue");
    second.reply([call("read", { path: "." })]);

    const third = await session.nextTurn("the request that takes the Send");
    expect(newInput(third.request)).toContain(send.body);
    expectLists(third, kept, [send.body], "the Send beside the turn that takes it");
    third.reply([call("read", { path: "." })]);

    const fourth = await session.nextTurn("the request after the session's reply to the Send");
    expect(newInput(fourth.request)).not.toContain(send.body);
    expectLists(fourth, kept);
    expect(answersLists(fourth.request).at(-1)).toContain(send.body);
    fourth.reply([text("Read the Send.")]);
    await session.settled();
  }
);

// Dispatch lists a person's message from the moment the listener stored it for the session, which
// is before the session holds its frame: a session that is not running has its frames stored and
// relayed once it runs. Here Dispatch lists a Send and a message on an issue from the start while
// the stand-in listener relays neither frame, so the session has neither when its first request
// reads the list. Then both frames come: the Send, which is the user's own turn and starts one of
// its own, and, while that turn's request is held, the message on the issue, a card the host takes
// at a step of that run.
test.skipIf(skip)(
  "a message whose frame has not reached the session is in no list until it is taken",
  async () => {
    const session = await startSession();
    const comment = commentItem(10);
    const reference = personMessage("REFERENCE", "h");
    const kept = [comment.text, reference.body];
    const send = personMessage("SEND", "h2");
    const onIssue = personMessage("ISSUE", "h3");
    session.listAnswers([
      messageItem(session.sid, onIssue, 1, { onIssue: true, targeted: true }),
      messageItem(session.sid, send, 2, { targeted: true }),
      messageItem(session.sid, reference, 5, { onIssue: true }),
      comment,
    ]);
    await session.command({ type: "prompt", message: "Start case h." });
    const first = await session.nextTurn("the first model request");
    expectLists(first, kept);
    first.reply([text("Answered case h.")]);
    await session.settled();

    await session.send("h2", send);
    const sendTurn = await session.nextTurn("the turn the Send started");
    expect(newInput(sendTurn.request)).toContain(send.body);
    expectLists(sendTurn, kept);
    await session.issueMessage("h3", onIssue);
    // The card waits as an aside for a step boundary of the run, so each request until one takes
    // it is answered with another `read` call, and the run goes on to its next step.
    sendTurn.reply([call("read", { path: "." })]);
    let taking = await session.nextTurn("the request after the Send's turn");
    for (let step = 1; ; step += 1) {
      const tookCard = ownMessages(taking.request.body).some(
        (message) => !isAnswersList(message) && JSON.stringify(message).includes(onIssue.body)
      );
      expectLists(taking, kept);
      if (tookCard) break;
      if (step === 3) {
        throw new Error(`none of the ${step} requests after the Send's turn took the card`);
      }
      taking.reply([call("read", { path: "." })]);
      taking = await session.nextTurn("a later step of the run, until one takes the card");
    }
    taking.reply([call("read", { path: "." })]);

    const after = await session.nextTurn("the request after the session's reply to the card");
    expect(newInput(after.request)).not.toContain(send.body);
    expect(newInput(after.request)).not.toContain(onIssue.body);
    expectLists(after, kept);
    const newest = answersLists(after.request).at(-1);
    expect(newest).toContain(send.body);
    expect(newest).toContain(onIssue.body);
    after.reply([text("Read the Send and the message on the issue.")]);
    await session.settled();
    // Check the pre-relay request after driving both takes, so even a failing run exercises the
    // later request that must list both messages.
    expectLists(
      first,
      kept,
      [send.body, onIssue.body],
      "a person's message whose frame has not reached the session"
    );
  }
);
