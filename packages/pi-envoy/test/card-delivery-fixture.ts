import { expect } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import {
  DISPATCH_AS_OF_HEADER,
  type Envelope,
  EnvelopeSchema,
  LISTENER_CALL_ATTEMPTS,
  LISTENER_CALL_TIMEOUT_MS,
} from "@legion/contracts";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import {
  type Block,
  type Cleanup,
  deleteRelayCapturingStreams,
  deliveryFor,
  messageStream,
  type OmpNatsGuard,
  ompNatsGuard,
  ompRoot,
  type Request,
  type Rpc,
  resumeId,
  sendRelayFrame,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled, timeLeft, until as waitUntil } from "@legion/test-fixtures/wait";
import { connect, createInbox, headers, type NatsConnection, StringCodec } from "nats";
import { z } from "zod";
import {
  heldCommandExtension,
  ISSUE,
  type JournalEntry,
  MINUTE,
  mainRecordsExtension,
  type PersonMessage,
  personMessage,
  type RouteResponse,
  readJournal,
  type Served,
  silentCommandExtension,
  untypedHostExtension,
} from "./answers-list-stages";
import { readCardLines } from "./card-entries";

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
// without both skips, except on GitHub Actions, where //packages/pi-envoy:bun_test_delivery_omp
// declares both, the omp tool and its own NATS service (`ompNatsGuard`).

/** Owns one test file's cleanup stack. Register `cleanupRow` with that file's `afterEach`. */
export function createCardDeliveryFixture() {
  const { skip, setup } = ompNatsGuard();
  const cleanup: Cleanup = [];
  return {
    skip,
    cleanup,
    startSession: startSession.bind(undefined, setup, cleanup),
    async cleanupRow() {
      for (const step of cleanup.splice(0).reverse()) await step();
    },
  };
}

/** The Dispatch token the session is handed. */
const DISPATCH_TOKEN = fixtureSecret("dsp");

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

export function text(reply: string): Block {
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
 * A person's message delivered to session `sid`, as the listener hands the session its delivery
 * frame (envoy.test.ts's `directDispatchEnvelope`): the person as the event's actor, attempt 1 in
 * `mode`, targeted at the session unless `place.target` names another party, such as a role the
 * session holds (`role:<name>`). With no `place.issueKey` it is a direct Send from Dispatch's
 * Agents page, which the session takes as the user's own turn; with one it is a message on that
 * issue, which no session takes as a turn (`acceptUserTurn` takes a direct message alone), so the
 * session shows it as a card.
 */
function dispatchMessageEnvelope(
  sid: string,
  messageID: string,
  body: string,
  label: string,
  mode: "aside" | "btw" | "steer",
  place: { readonly issueKey?: string; readonly target?: string } = {}
): string {
  const actor = { id: "alice", kind: "user" };
  const issueKey = place.issueKey ?? null;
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
          target: place.target ?? `session:${sid}`,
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

/** One Messages request the stand-in holds until the test answers it. */
export interface Turn {
  readonly request: Request;
  /** Its position among every Messages request the session sent, from 0. */
  readonly index: number;
  /** The answers response the stand-in served last before this request reached it, which is the
   *  one the request's list was read from; undefined where none was served. */
  readonly served: Served | undefined;
  /** Answers it with `blocks`, reporting `inputTokens` of input usage. */
  reply(blocks: readonly Block[], inputTokens?: number): void;
}

/** The fields of `get_state`'s answer (the pin's `RpcSessionState`) the cases read. */
const RpcStateSchema = z.object({
  isSettled: z.boolean(),
  sessionFile: z.string().optional(),
  queuedMessages: z.object({ steering: z.array(z.string()) }),
});

/**
 * What one life of a session loads: `envoy`, the plugin's entry (`PLUGIN_ENTRY`); `untyped`, the
 * same entry on a host without typed input (`untypedHostExtension`); `none`, no plugin, for a life
 * that leaves the records the plugin at main leaves (`mainRecordsExtension`) before this plugin
 * first runs on the session.
 */
type Plugin = "envoy" | "untyped" | "none";

/**
 * The plugin entry every life loads: this checkout's `envoy.ts`, or the file
 * `LEGION_TEST_PI_ENVOY_ENTRY` names, for a run that reads the same responses through another
 * build of the plugin, a released one's `dist/envoy.js` among them. Only the row that compares a
 * response with the `targeted` field and the same response without it holds for any build; every
 * other row that uses this fixture holds for this checkout's plugin.
 */
const PLUGIN_ENTRY =
  process.env.LEGION_TEST_PI_ENVOY_ENTRY ?? path.join(import.meta.dir, "../extensions/envoy.ts");

/** The file a session's `/silent` (`silentCommandExtension`) appends its line to each time the host
 *  runs it, in the session's root. */
export function silentRanFile(root: string): string {
  return path.join(root, "silent-ran");
}

/** The files of a session's `/held` (`heldCommandExtension`), in the session's root: the line its
 *  handler appends when the host starts it, the line it appends when it ends, and the file whose
 *  presence holds it. */
export function heldFiles(root: string): {
  readonly started: string;
  readonly ran: string;
  readonly hold: string;
} {
  return {
    started: path.join(root, "held-started"),
    ran: path.join(root, "held-ran"),
    hold: path.join(root, "held-hold"),
  };
}

/** A running session with pi-envoy, a real NATS connection to it, and what it sent the stand-in. */
export interface CardSession {
  readonly root: string;
  /** The session id the plugin registered with the listener, which its frames are relayed to and
   *  its answers are read for: the Oh My Pi session's own id, which a resume keeps. Throws while no
   *  plugin has registered one. */
  readonly sid: string;
  /** Every Messages request so far, in arrival order, of every life. */
  readonly turns: readonly Turn[];
  /** Every RPC frame so far, in order, of every life. */
  readonly frames: readonly object[];
  /** Every request the stand-in served, in arrival order. */
  readonly requests: readonly Request[];
  /** The first Messages request not yet taken that `which` accepts (any, by default), once it
   *  arrives. */
  nextTurn(what: string, which?: (turn: Turn) => boolean): Promise<Turn>;
  /** Publishes a card and resolves once the session's subscription has taken its frame. */
  card(label: string): Promise<string>;
  topicCard(topic: string, label: string): Promise<void>;
  readonly agentSends: readonly Envelope[];
  agentFrame(envelope: Envelope): Promise<void>;
  /** Core NATS reports no responder when this id has no native delivery subscription. */
  expectNoNativeRelay(id: string): Promise<void>;
  /** Publishes a person's Send, `message` or one minted from `label`, in `mode` (a Send, `steer`,
   *  by default), stored by the listener at `storedAt` (now by default), and resolves with its body
   *  once the session asked Dispatch to accept it. The accept answers the body and the mode. */
  send(
    label: string,
    message?: PersonMessage,
    options?: { readonly mode?: "aside" | "steer"; readonly storedAt?: string }
  ): Promise<string>;
  /** Publishes `message` as a person's message on issue `issueKey` (ISSUE by default) targeted at
   *  the session, or at `target` where given (a role the session holds, `role:<name>`), in
   *  `steer`, stored by the listener at `storedAt` (now by default), and resolves once the
   *  session's subscription has taken its frame: the session shows it as a card. */
  issueMessage(
    label: string,
    message: PersonMessage,
    options?: {
      readonly storedAt?: string;
      readonly issueKey?: string;
      readonly target?: string;
    }
  ): Promise<void>;
  /** Publishes `message` as a person's BTW to the session, its first delivery, and resolves once
   *  the session's subscription has taken its frame: the session answers it in a side turn. */
  btw(label: string, message: PersonMessage): Promise<void>;
  /** Makes Dispatch's answers route serve `response` as it is, naming the cut `asOf` where given
   *  (`Dispatch-As-Of`), from the next read on. Until a case calls this it serves no item. */
  answers(response: RouteResponse, asOf?: string): void;
  /** The body of the session's reply on Dispatch to message `messageID`, once it is posted. */
  reply(messageID: string, what: string): Promise<Record<string, unknown>>;
  /** Whether the session has posted a reply to message `messageID`. */
  replied(messageID: string): boolean;
  /**
   * Relays one late BTW to the session as the listener relays a session's consumer, and resolves
   * with the body it carries once the session has answered the frame `done`: the card is written.
   */
  lateBtw(label: string): Promise<string>;
  /** Sends one RPC command to the live omp and resolves with its response frame. */
  command(command: Record<string, unknown>): Promise<Record<string, unknown>>;
  state(): Promise<z.infer<typeof RpcStateSchema>>;
  /** Resolves once `get_state` reports the session settled. */
  settled(): Promise<void>;
  /** The session file's `envoy-message` custom messages, as raw JSON lines, read once that file
   * ends on a finished line, so an exact count of them is not one short (`readCardLines`). */
  cardEntries(): Promise<string[]>;
  /** Every entry of the file the live omp writes the session to, as the host wrote it. */
  journal(): Promise<JournalEntry[]>;
  /** Ends the live omp, as a pod's omp ends when the session stops, and starts another that
   *  resumes the same session (`--resume <id>`) with `plugin` (`envoy` by default); resolves once
   *  a plugin it loads has registered the session with the listener. */
  restart(plugin?: Plugin): Promise<void>;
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
 * Starts the real Oh My Pi in RPC mode with only `plugin` loaded (`Plugin`; the plugin's entry by
 * default), and `mainRecordsExtension` beside it in every life where `mainRecords` asks, against
 * one stand-in that is the model gateway, the Envoy listener and Dispatch, and the NATS server
 * `setup` names. `config` lines go into the profile's config.yml. Resolves once a plugin it loads
 * has registered the session's id with the listener, and the test holds a NATS connection. With
 * `holdStartup` the stand-in holds its answer to every registration until `releaseStartup`:
 * envoy.ts's `session_start` awaits the first (`reconcileNow` registers once the relay subject is
 * open), so the host is still inside its startup, before it starts any extension send; on the
 * pinned build it reads RPC input then and answers a command that starts no turn, and holds one
 * that starts a turn until startup is over (`rpc-mode.ts` `waitsForStartup`). The registration is
 * one listener call, which the client gives up after LISTENER_CALL_ATTEMPTS attempts of
 * LISTENER_CALL_TIMEOUT_MS each, and the pass does not send it again, so a held startup lasts
 * until the row's release or about 10.25 s, whichever comes first, or less where the host's 30 s
 * session_start cap comes first (`startupEnded` names which). The pass's own deadline is set to the
 * row's time left, so it is never the bound. With `holdSetup` it holds the first open-asks read,
 * which the host's prompt setup awaits (`before_agent_start`), until `releaseSetup`. With
 * `silentCommand` every life also loads `silentCommandExtension`, whose `/silent` writes its line
 * to `silentRanFile(root)` each time the host runs it, and with `heldCommand` it loads
 * `heldCommandExtension`, whose `/held` runs while `heldFiles(root).hold` exists.
 */
async function startSession(
  setup: OmpNatsGuard["setup"],
  cleanup: Cleanup,
  options: {
    readonly config?: readonly string[];
    readonly holdStartup?: boolean;
    readonly holdSetup?: boolean;
    readonly plugin?: Plugin;
    readonly mainRecords?: boolean;
    readonly silentCommand?: boolean;
    readonly heldCommand?: boolean;
    readonly answerNonToolCalls?: boolean;
    readonly subagentDirect?: boolean;
    readonly watchAgentParking?: boolean;
    readonly probeTaskThreads?: boolean;
  } = {}
): Promise<CardSession> {
  const {
    config = [],
    holdStartup = false,
    holdSetup = false,
    plugin = "envoy",
    mainRecords = false,
    silentCommand = false,
    heldCommand = false,
  } = options;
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
  /** What the answers route serves (`answers`): nothing for the session unless a case says. */
  let answering: { readonly response: RouteResponse; readonly asOf?: string } | undefined;
  /** The answers response the stand-in served last, and when. */
  let lastServed: Served | undefined;
  /** The body and mode each published Send's message id carries, which the accept answers with. */
  const sends = new Map<string, { readonly body: string; readonly mode: "aside" | "steer" }>();
  const agentSends: Envelope[] = [];
  const registrationsByTopic = new Map<string, Set<string>>();
  const answerStandin: Parameters<typeof serveStandin>[1] = async (url, body, request) => {
    if (url.pathname === "/anthropic/v1/messages") {
      if (options.answerNonToolCalls && (!Array.isArray(body.tools) || body.tools.length === 0)) {
        return new Response(messageStream([text("Watcher")], "msg_auxiliary"), {
          headers: { "content-type": "text/event-stream" },
        });
      }
      endStartup(
        "a model turn reached the stand-in while it still held the startup's registration: a " +
          "turn started inside the host's startup, or the host ended its startup at its " +
          "session_start cap (EXTENSION_HANDLER_TIMEOUT_MS, 30 s, Oh My Pi runner.ts:154)"
      );
      const index = turns.length;
      const answer = Promise.withResolvers<string>();
      turns.push({
        request: { path: url.pathname, body },
        index,
        served: lastServed,
        reply: (blocks, inputTokens) =>
          answer.resolve(messageStream(blocks, `msg_${index}`, inputTokens)),
      });
      return new Response(await answer.promise, {
        headers: { "content-type": "text/event-stream" },
      });
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    // An unavailable open-asks read arms no run-end self-check, so every Messages request is a
    // turn of the conversation, a side turn or a compaction's summary call. A held setup holds
    // the first read.
    if (url.pathname === "/api/v1/asks/open") {
      if (setupHold !== undefined) {
        const held = setupHold.promise;
        setupHold = undefined;
        await held;
      }
      return new Response("unavailable", { status: 503 });
    }
    // The answers route serves the response the case set, as it is, and filters nothing: the
    // response the real route gives for the case's items. A case that sets none gets no item, so
    // its requests carry no list.
    const answers = /^\/api\/v1\/agents\/([^/]+)\/answers$/.exec(url.pathname);
    if (answers !== null) {
      const current = answering;
      if (current === undefined) {
        return Response.json({
          session_id: decodeURIComponent(answers[1] ?? ""),
          since: new Date(Date.now() - 72 * 60 * MINUTE).toISOString(),
          total: 0,
          items: [],
        });
      }
      lastServed = { ...current, at: Date.now() };
      return Response.json(
        current.response,
        current.asOf === undefined ? {} : { headers: { [DISPATCH_AS_OF_HEADER]: current.asOf } }
      );
    }
    const accept = url.pathname.match(/^\/api\/v1\/messages\/([^/]+)\/deliveries\/(\d+)\/accept$/);
    if (accept !== null) {
      const messageID = accept[1] as string;
      const stored = sends.get(messageID);
      return Response.json({
        message_id: messageID,
        body: stored?.body ?? "",
        delivery: stored?.mode ?? "steer",
        accepted_as: "user_turn",
        attempt: Number(accept[2]),
      });
    }
    // The session's reply to a person's message (`POST /api/v1/messages/{id}/reply`): what a
    // command printed, a BTW's answer, or why it was not run. `requests` keeps its body.
    if (/^\/api\/v1\/messages\/[^/]+\/reply$/.test(url.pathname)) {
      return Response.json({}, { status: 201 });
    }
    if (url.pathname === "/v1/messages/send") {
      const recipient = z.string().min(1).parse(body.target_session);
      const eventID = randomUUID();
      const envelope = EnvelopeSchema.parse({
        event_id: eventID,
        source: "agent",
        source_event_id: eventID,
        source_session: body.source_session,
        topic: `notifications.agent.${recipient}`,
        dedupe_key: `agent.${recipient}.${eventID}`,
        issued_at: Date.now(),
        payload_summary: body.message,
        payload: body.message,
        trace_id: eventID,
        in_reply_to: body.in_reply_to,
        expects_reply: body.expects_reply,
      });
      agentSends.push(envelope);
      return Response.json({ ...envelope, recipient });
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
      const topics = z.array(z.string()).parse(body.topics ?? []);
      registrationsByTopic.set(id, new Set(topics));
      // Every registration the listener accepts is answered the consumer it gave the session,
      // and one it can give none is refused (INFRA-771): a session receives only what its own
      // consumer holds, and the plugin fails a registration answered no delivery.
      return Response.json({
        ...interest,
        topics,
        ...(options.subagentDirect ? { subagent_direct: true } : {}),
        ...deliveryFor(url.pathname, body, id),
      });
    }
    if (url.pathname === "/v1/interests/unsubscribe") {
      const registeredTopics = registrationsByTopic.get(id);
      for (const topic of z.array(z.string()).parse(body.topics ?? []))
        registeredTopics?.delete(topic);
      return Response.json({ ...interest, topics: [...(registeredTopics ?? [])] });
    }
    return Response.json({ ...interest, topics: [] });
  };
  // A nine-way task start can hold the earliest model request past Bun's default idle limit.
  const { requests, base } = serveStandin(
    cleanup,
    answerStandin,
    options.probeTaskThreads ? { idleTimeout: 0 } : undefined
  );
  // A request still held at the end (an aborted one, a held registration or open-asks read) is
  // answered, so the server stops at once.
  cleanup.push(async () => {
    releaseStartup();
    releaseSetup();
    for (const turn of turns) turn.reply([text("Case over.")]);
  });
  await writeStandinProfile(home, base, config);

  /** The files a life with `which` loads: the plugin as `which` names it, and the records of main,
   *  the `/silent` command and the `/held` command where the case asked for them. */
  const extensionsFor = async (which: Plugin): Promise<string[]> => {
    const loaded: string[] = [];
    if (which === "envoy") loaded.push(PLUGIN_ENTRY);
    if (which === "untyped") {
      const facade = path.join(root, "untyped-host.ts");
      await writeFile(facade, untypedHostExtension(PLUGIN_ENTRY, facade));
      loaded.push(facade);
    }
    if (mainRecords) {
      const records = path.join(root, "main-records.ts");
      await writeFile(records, mainRecordsExtension());
      loaded.push(records);
    }
    if (silentCommand) {
      const command = path.join(root, "silent-command.ts");
      await writeFile(command, silentCommandExtension(silentRanFile(root)));
      loaded.push(command);
    }
    if (heldCommand) {
      const command = path.join(root, "held-command.ts");
      const files = heldFiles(root);
      await writeFile(command, heldCommandExtension(files.started, files.ran, files.hold));
      loaded.push(command);
    }
    if (options.watchAgentParking) {
      const watcher = path.join(root, "park-watcher.ts");
      await writeFile(
        watcher,
        `
import { AgentRegistry } from "@oh-my-pi/pi-coding-agent";
export default function (pi) {
  pi.on("session_shutdown", async (_event, ctx) => {
    const file = ctx.sessionManager.getSessionFile();
    if (file === undefined) return;
    const ref = AgentRegistry.global().list().find((agent) => agent.sessionFile === file);
    if (ref?.status !== "parked") return;
    const marker = ${JSON.stringify(path.join(root, "parked-agent"))};
    await Bun.write(
      ${options.probeTaskThreads ? 'marker + "-" + encodeURIComponent(ctx.sessionManager.getSessionId())' : "marker"},
      ref.id
    );
  });
}
`
      );
      loaded.push(watcher);
    }
    if (options.probeTaskThreads) {
      const probe = path.join(root, "task-thread-probe.ts");
      await writeFile(
        probe,
        `
import { isMainThread } from "node:worker_threads";
export default function (pi) {
  pi.registerTool({
    name: "fixture_task_thread",
    label: "Task thread",
    description: "Report the thread and host session executing this tool",
    parameters: pi.zod.object({}),
    execute: async (_id, _params, _signal, _onUpdate, ctx) => ({
      content: [{ type: "text", text: JSON.stringify({
        main: isMainThread,
        sessionId: ctx.sessionManager.getSessionId(),
      }) }],
    }),
  });
}
`
      );
      loaded.push(probe);
    }
    return loaded;
  };

  const frames: object[] = [];
  const responses = new Map<string, HeldAnswer<Record<string, unknown>>>();
  const closed: { error?: unknown } = {};
  /** The live omp, undefined while a restart has ended one and not yet started the next. */
  let live: Rpc | undefined;
  // Whether the live omp may still be appending to its session file, which decides whether a read
  // of that file withholds a last line with no newline yet (`cardEntries`, `journal`).
  let running = false;
  /** Starts omp over the session's directories with `which` loaded and `args` after the
   *  harness's flags. The end of a life fails the case only while it is the live one: a restart
   *  ends the life before it on purpose. */
  const start = async (which: Plugin, args: readonly string[]): Promise<void> => {
    const extensions = await extensionsFor(which);
    const life = spawnRpc(
      binary,
      {
        extensions,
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
        args,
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
    live = life;
    running = true;
    life.closed.catch((error: unknown) => {
      if (live === life) closed.error = error;
    });
    void life.exited.then(() => {
      if (live === life) running = false;
    });
  };

  /** The session ids of the registrations the stand-in listener got, in order. */
  const registrations = (): string[] =>
    requests.flatMap((request) =>
      request.path === "/v1/interests/subscribe" &&
      typeof request.body.session_id === "string" &&
      request.body.session_id !== ""
        ? [request.body.session_id]
        : []
    );
  let sid: string | undefined;
  const registered = (seen: number): Promise<string> =>
    until("the session's registration with the listener", () => registrations()[seen], closed);
  await start(plugin, []);
  if (plugin !== "none") sid = await registered(0);
  const currentSid = (): string => {
    if (sid === undefined) {
      throw new Error("no plugin has registered the session with the listener yet");
    }
    return sid;
  };

  const connection: NatsConnection = await connect({ servers: nats });
  cleanup.push(() => connection.close());
  // No stream another suite left on this server may answer the frames
  // (`deleteRelayCapturingStreams`).
  await deleteRelayCapturingStreams(connection);
  const codec = StringCodec();
  // The subject the stream stored a message on, which every frame carries: the session's own
  // inbox, where the listener's role lane forwards a role card and Dispatch addresses a Send. A
  // session always follows it, so no frame of a case is dropped by the follow filter.
  const stored = (): string => `notifications.agent.${currentSid()}`;

  // Sends one frame as the listener's relay sends it (`sendRelayFrame`), under the sequence
  // after the last: one stream for the whole case, across every life of the session. A run whose
  // binary died fails the wait at once rather than at the frame's own deadline. The sends end at
  // the row's deadline, as every other wait of the row does, rather than a fixed span after they
  // start (the helper's own default); `timeLeft()` reads a fraction of a millisecond, and the
  // helper's refusal names the bound it kept, so it is floored.
  let streamSeq = 0;
  const relayFrame = async (
    what: string,
    envelope: string,
    storedAt?: string,
    subject = stored()
  ): Promise<void> => {
    streamSeq += 1;
    const within = Math.floor(timeLeft());
    try {
      await sendRelayFrame({
        connection,
        newHeaders: headers,
        sessionID: currentSid(),
        subject,
        payload: codec.encode(envelope),
        seq: streamSeq,
        ...(storedAt === undefined ? {} : { storedAt }),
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

  const claimed = new Set<number>();
  const session: CardSession = {
    root,
    get sid() {
      return currentSid();
    },
    turns,
    frames,
    requests,
    async nextTurn(what, which = () => true) {
      const turn = await until(
        what,
        () => turns.find((each) => !claimed.has(each.index) && which(each)),
        closed
      );
      claimed.add(turn.index);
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
    async topicCard(topic, label) {
      await relayFrame(
        `the session to take topic card ${label}`,
        JSON.stringify({
          event_id: `evt-${label}`,
          source: "github",
          source_event_id: label,
          topic,
          dedupe_key: `github.${label}`,
          issued_at: Date.now(),
          payload_summary: label,
          trace_id: `trace-${label}`,
        }),
        undefined,
        topic
      );
    },
    agentSends,
    async agentFrame(envelope) {
      const recipient = currentSid();
      if (!registrationsByTopic.get(recipient)?.has(envelope.topic)) {
        throw new Error(`consumer ${recipient} is not registered for ${envelope.topic}`);
      }
      await relayFrame(
        `the session ${recipient} to take agent message ${envelope.event_id}`,
        JSON.stringify(envelope),
        undefined,
        envelope.topic
      );
    },
    async expectNoNativeRelay(id) {
      await expect(connection.request(deliverSubject(id), codec.encode(""))).rejects.toMatchObject({
        code: "503",
      });
    },
    async send(label, message = personMessage("SEND", label), sendOptions = {}) {
      const { mode = "steer", storedAt } = sendOptions;
      sends.set(message.id, { body: message.body, mode });
      await relayFrame(
        `the session to take Send ${label}`,
        dispatchMessageEnvelope(currentSid(), message.id, message.body, label, mode),
        storedAt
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
    async issueMessage(label, message, issueOptions = {}) {
      const { storedAt, issueKey = ISSUE.key, target } = issueOptions;
      await relayFrame(
        `the session to take the message ${label} on ${issueKey}`,
        dispatchMessageEnvelope(currentSid(), message.id, message.body, label, "steer", {
          issueKey,
          ...(target === undefined ? {} : { target }),
        }),
        storedAt
      );
    },
    async btw(label, message) {
      await relayFrame(
        `the session to take BTW ${label}`,
        dispatchMessageEnvelope(currentSid(), message.id, message.body, label, "btw")
      );
    },
    answers(response, asOf) {
      answering = asOf === undefined ? { response } : { response, asOf };
    },
    async reply(messageID, what) {
      return until(
        what,
        () =>
          requests.find((request) => request.path === `/api/v1/messages/${messageID}/reply`)?.body,
        closed
      );
    },
    replied(messageID) {
      return requests.some((request) => request.path === `/api/v1/messages/${messageID}/reply`);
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
      frame.set(RelayHeader.subject, stored());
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
        deliverSubject(currentSid()),
        codec.encode(dispatchMessageEnvelope(currentSid(), randomUUID(), body, label, "btw")),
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
      const rpc = live;
      if (rpc === undefined) throw new Error(`omp is restarting: ${String(command.type)} not sent`);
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
    async journal() {
      // Read in the order `cardEntries` reads, for the same reason.
      const writer = running ? "alive" : "gone";
      const file = (await session.state()).sessionFile;
      if (file === undefined) throw new Error("get_state named no session file");
      return readJournal(file, writer);
    },
    async restart(which = "envoy") {
      const ending = live;
      live = undefined;
      // omp exits once its stdin closes, as a pod's omp ends when its session stops, and the next
      // one resumes the session from its transcript.
      await ending?.end();
      const seen = registrations().length;
      await start(which, ["--resume", await resumeId(sessions)]);
      if (which !== "none") sid = await registered(seen);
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
