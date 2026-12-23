import { afterEach, expect, test } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { rm, writeFile } from "node:fs/promises";
import * as path from "node:path";
import {
  DISPATCH_AS_OF_HEADER,
  type Envelope,
  EnvelopeSchema,
  LISTENER_CALL_ATTEMPTS,
  LISTENER_CALL_TIMEOUT_MS,
  SHELL_INPUT_CAPABILITY,
} from "@legion/contracts";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import {
  type Block,
  type Cleanup,
  call,
  deleteRelayCapturingStreams,
  deliveryFor,
  isSelfCheck,
  isSummarization,
  messageStream,
  newestMessage,
  ompNatsGuard,
  ompRoot,
  type Request,
  type Rpc,
  resumeId,
  sendRelayFrame,
  serveStandin,
  spawnRpc,
  toolResultsIn,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { shellQuote } from "@legion/pi-shared/test/test-paths";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled, timeLeft, until as waitUntil } from "@legion/test-fixtures/wait";
import { decode } from "@toon-format/toon";
import { connect, createInbox, headers, type NatsConnection, StringCodec } from "nats";
import { z } from "zod";
import {
  answerItem,
  answersSent,
  cappedTail,
  cardNaming,
  carriesAsNewInput,
  commandItem,
  commentItem,
  entriesWhere,
  expectedListBlock,
  forSession,
  HELD_COMMAND,
  handledAttemptNaming,
  heldCommandExtension,
  ISSUE,
  type JournalEntry,
  journalEvidence,
  ListHistory,
  listBlocks,
  MINUTE,
  mainRecordsExtension,
  messageItem,
  messageOf,
  newestFirst,
  newInput,
  newInputIds,
  type PersonMessage,
  personMessage,
  type RecordedAnswers,
  type RouteItem,
  type RouteResponse,
  readJournal,
  recordedAnswers,
  recordedItem,
  replyItem,
  routeResponse,
  type Served,
  SILENT_COMMAND,
  silentCommandExtension,
  takeRecordNaming,
  targetedIds,
  untypedHostExtension,
  userMessageTagged,
  userMessageUntagged,
  waitsForATake,
  withOutcome,
  withoutTargeted,
} from "../test/answers-list-stages";
import { readCardLines } from "../test/card-entries";

const { skip, setup } = ompNatsGuard();
const DISPATCH_TOKEN = fixtureSecret("dsp");

const WAKE_TEXT = /Envoy messages? above arrived with no turn to read (it|them)/;

const RELAY_STREAM = "card-delivery-stream";

interface HeldAnswer<T> {
  readonly promise: Promise<T>;
  resolve(value: T): void;
  reject(reason?: unknown): void;
}

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

function text(reply: string): Block {
  return { type: "text", text: reply };
}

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

interface Turn {
  readonly request: Request;
  readonly index: number;
  readonly served: Served | undefined;
  reply(blocks: readonly Block[], inputTokens?: number): void;
}

const RpcStateSchema = z.object({
  isSettled: z.boolean(),
  sessionFile: z.string().optional(),
  queuedMessages: z.object({ steering: z.array(z.string()) }),
});

type Plugin = "envoy" | "untyped" | "none";

const PLUGIN_ENTRY =
  process.env.LEGION_TEST_PI_ENVOY_ENTRY ?? path.join(import.meta.dir, "envoy.ts");

function silentRanFile(root: string): string {
  return path.join(root, "silent-ran");
}

function heldFiles(root: string): {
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

interface CardSession {
  readonly root: string;
  readonly sid: string;
  readonly turns: readonly Turn[];
  readonly frames: readonly object[];
  readonly requests: readonly Request[];
  nextTurn(what: string, which?: (turn: Turn) => boolean): Promise<Turn>;
  card(label: string): Promise<string>;
  topicCard(topic: string, label: string): Promise<void>;
  readonly agentSends: readonly Envelope[];
  agentFrame(envelope: Envelope): Promise<void>;
  expectNoNativeRelay(id: string): Promise<void>;
  send(
    label: string,
    message?: PersonMessage,
    options?: { readonly mode?: "aside" | "steer"; readonly storedAt?: string }
  ): Promise<string>;
  issueMessage(
    label: string,
    message: PersonMessage,
    options?: {
      readonly storedAt?: string;
      readonly issueKey?: string;
      readonly target?: string;
    }
  ): Promise<void>;
  btw(label: string, message: PersonMessage): Promise<void>;
  answers(response: RouteResponse, asOf?: string): void;
  reply(messageID: string, what: string): Promise<Record<string, unknown>>;
  replied(messageID: string): boolean;
  lateBtw(label: string): Promise<string>;
  command(command: Record<string, unknown>): Promise<Record<string, unknown>>;
  state(): Promise<z.infer<typeof RpcStateSchema>>;
  settled(): Promise<void>;
  cardEntries(): Promise<string[]>;
  journal(): Promise<JournalEntry[]>;
  restart(plugin?: Plugin): Promise<void>;
  until<T>(what: string, probe: () => T | undefined | Promise<T | undefined>): Promise<T>;
  releaseStartup(): void;
  startupEnded(): string | undefined;
  setupHeld(): Promise<void>;
  releaseSetup(): void;
}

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

async function startSession(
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
  let abandonedAttempts = 0;
  let setupHold = holdSetup ? Promise.withResolvers<void>() : undefined;
  const releaseSetup = setupHold?.resolve ?? (() => undefined);
  const turns: Turn[] = [];
  let answering: { readonly response: RouteResponse; readonly asOf?: string } | undefined;
  let lastServed: Served | undefined;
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
    if (url.pathname === "/api/v1/asks/open") {
      if (setupHold !== undefined) {
        const held = setupHold.promise;
        setupHold = undefined;
        await held;
      }
      return new Response("unavailable", { status: 503 });
    }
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
  const { requests, base } = serveStandin(
    cleanup,
    answerStandin,
    options.probeTaskThreads ? { idleTimeout: 0 } : undefined
  );
  cleanup.push(async () => {
    releaseStartup();
    releaseSetup();
    for (const turn of turns) turn.reply([text("Case over.")]);
  });
  await writeStandinProfile(home, base, config);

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
  let live: Rpc | undefined;
  let running = false;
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
  await deleteRelayCapturingStreams(connection);
  const codec = StringCodec();
  const stored = (): string => `notifications.agent.${currentSid()}`;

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
      streamSeq += 1;
      frame.set(RelayHeader.streamSeq, String(streamSeq));
      frame.set(RelayHeader.streamID, RELAY_STREAM);
      frame.set(RelayHeader.delivered, "2");
      frame.set(RelayHeader.storedAt, new Date().toISOString());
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
      const writer = running ? "alive" : "gone";
      const file = (await session.state()).sessionFile;
      if (file === undefined) throw new Error("get_state named no session file");
      return readCardLines(file, writer);
    },
    async journal() {
      const writer = running ? "alive" : "gone";
      const file = (await session.state()).sessionFile;
      if (file === undefined) throw new Error("get_state named no session file");
      return readJournal(file, writer);
    },
    async restart(which = "envoy") {
      const ending = live;
      live = undefined;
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

test.skipIf(skip)(
  "a task subagent reads a GitHub check from the parent's relay, not the parent",
  async () => {
    const session = await startSession({ answerNonToolCalls: true });
    const topic = "notifications.github.acme.widgets.pr.42.checks";
    const update = "Subscription fixture: checks passed.";
    const assignment = "Subscribe to the GitHub check.";
    const childTurn = (turn: Turn) =>
      conversation(turn.request).includes(assignment) &&
      !conversation(turn.request).includes("Start the check watcher.");
    await session.command({ type: "prompt", message: "Start the check watcher." });
    const first = await session.nextTurn("the parent's first model request");
    first.reply([
      call("task", {
        i: "Starting check watcher",
        context: "This task has its own conversation.",
        tasks: [
          { name: "Watcher", task: assignment, solutionSpace: "Call the subscription tool." },
        ],
      }),
    ]);
    const child = await session.nextTurn(
      "the watcher starts with the write tool",
      (turn) => childTurn(turn) && JSON.stringify(turn.request.body.tools ?? []).includes('"write"')
    );
    child.reply([
      call("write", { path: "xd://envoy_subscribe", content: JSON.stringify({ topics: [topic] }) }),
    ]);
    const followed = await session.nextTurn(
      "the watcher receives the subscription result",
      (turn) => childTurn(turn) && conversation(turn.request).includes('"tool_result"')
    );
    const result = conversation(followed.request);
    if (!result.includes(`Subscribed: ${topic}`)) {
      throw new Error(`watcher did not subscribe: ${result.slice(-1600)}`);
    }
    const registration = session.requests.find(
      ({ path, body }) =>
        path === "/v1/interests/subscribe" &&
        Array.isArray(body.topics) &&
        body.topics.includes(topic)
    );
    expect(registration?.body.session_id).toBe(session.sid);

    await session.topicCard(topic, update);
    followed.reply([text("I subscribed.")]);
    const delivery = await session.nextTurn("the watcher reads the check card", childTurn);
    expect(conversation(delivery.request)).toContain(update);
    delivery.reply([text("I received the check.")]);
    const parent = await session.nextTurn(
      "the parent sees the task result",
      (turn) => !childTurn(turn)
    );
    expect(conversation(parent.request)).not.toContain(update);
    parent.reply([text("Done.")]);
    expect(await session.cardEntries()).not.toContainEqual(expect.stringContaining(update));
  }
);

for (const scenario of [
  "active",
  "parked",
  "legacy listener",
  "[worker-thread]",
  "[worker-thread] parked",
] as const) {
  test.skipIf(skip)(`task subagent direct reply: ${scenario}`, async () => {
    const supported = scenario !== "legacy listener";
    const parkedWorker = scenario === "[worker-thread] parked";
    const parked = scenario === "parked" || parkedWorker;
    const workerThread = scenario === "[worker-thread]" || parkedWorker;
    const session = await startSession({
      answerNonToolCalls: true,
      subagentDirect: supported,
      watchAgentParking: parked,
      ...(parked && !workerThread ? { config: ["task:", "  agentIdleTtlMs: 100"] } : {}),
      ...(workerThread
        ? {
            probeTaskThreads: true,
            config: [
              "task:",
              "  workerThreads: 1",
              "  maxConcurrency: 16",
              ...(parkedWorker ? ["  agentIdleTtlMs: 100"] : []),
              "tools:",
              "  xdev: false",
            ],
          }
        : {}),
    });
    const peer = await startSession();
    const assignment = "Ask the peer a question.";
    const assignments = workerThread
      ? Array.from({ length: 9 }, (_, index) => `[task-thread ${index + 1}] ${assignment}`)
      : [assignment];
    let replyingAssignment = assignment;
    const parentPrompt = "Start the worker that asks a peer.";
    const question = `Can the fixture proceed? ${randomUUID()}`;
    const answer = `The fixture can proceed. ${randomUUID()}`;
    const turnFor = (turn: Turn, task: string) => {
      const messages = conversation(turn.request);
      return messages.includes(task) && !messages.includes(parentPrompt);
    };
    const childTurn = (turn: Turn) => turnFor(turn, replyingAssignment);
    const parentTurn = workerThread
      ? (turn: Turn) => conversation(turn.request).includes(parentPrompt)
      : (turn: Turn) => !childTurn(turn);
    const tool = (name: string, args: Record<string, unknown> = {}) =>
      call("write", { path: `xd://${name}`, content: JSON.stringify(args) });
    const sessionTool = workerThread ? call : tool;

    await peer.command({ type: "prompt", message: "Wait for an Envoy question." });
    const waiting = await peer.nextTurn("the peer's first model request");
    waiting.reply([text("Ready.")]);
    await peer.settled();

    await session.command({ type: "prompt", message: parentPrompt });
    const first = await session.nextTurn("the parent's first model request");
    first.reply([
      call("task", {
        i: "Starting reply worker",
        context: "The worker has its own conversation.",
        tasks: assignments.map((task, index) => ({
          name: workerThread ? `Worker${index + 1}` : "Worker",
          task,
          solutionSpace: "Ask the peer with Envoy.",
        })),
      }),
    ]);
    let child: Turn;
    let workerSessionId: string | undefined;
    if (workerThread) {
      const firstTurns = await Promise.all(
        assignments.map((task) =>
          session.nextTurn(
            `${task} offers its thread probe`,
            (turn) =>
              turnFor(turn, task) &&
              JSON.stringify(turn.request.body.tools ?? []).includes('"fixture_task_thread"')
          )
        )
      );
      for (const turn of firstTurns) turn.reply([call("fixture_task_thread", {})]);
      const placements = await Promise.all(
        assignments.map(async (task) => {
          const turn = await session.nextTurn(`${task} reports its thread`, (turn) =>
            turnFor(turn, task)
          );
          const probe = toolResultsIn(turn.request).at(-1);
          if (probe === undefined || probe.is_error) {
            throw new Error(newestMessage(turn.request.body));
          }
          const { main, sessionId } = z
            .object({ main: z.boolean(), sessionId: z.string().min(1) })
            .parse(JSON.parse(probe.text));
          return { task, turn, main, sessionId };
        })
      );
      const offMain = placements.filter(({ main }) => !main);
      expect(offMain, "exactly one of the nine tasks must execute on a worker thread").toHaveLength(
        1
      );
      const worker = offMain[0];
      if (worker === undefined) throw new Error("Oh My Pi placed no task on a worker thread");
      ({ task: replyingAssignment, turn: child, sessionId: workerSessionId } = worker);
      for (const placement of placements) {
        if (placement.main) placement.turn.reply([text("I kept the task slot occupied.")]);
      }
    } else {
      child = await session.nextTurn(
        "the worker starts with the write tool",
        (turn) =>
          childTurn(turn) && JSON.stringify(turn.request.body.tools ?? []).includes('"write"')
      );
    }
    child.reply([sessionTool("envoy_whoami", {})]);
    const identified = await session.nextTurn("the worker reads its Envoy address", childTurn);
    const whoami = toolResultsIn(identified.request).at(-1);
    if (whoami === undefined || whoami.is_error) {
      throw new Error(newestMessage(identified.request.body));
    }
    const identity = z.object({ session_id: z.string().min(1) }).parse(JSON.parse(whoami.text));
    identified.reply([
      sessionTool("envoy_send", {
        session_id: peer.sid,
        message: question,
        expects_reply: "required",
      }),
    ]);
    const sent = await session.nextTurn("the worker reads the send confirmation", childTurn);
    const outbound = session.agentSends.find((event) => event.payload === question);
    if (outbound === undefined) throw new Error(newestMessage(sent.request.body));
    expect(outbound.source_session).toBe(identity.session_id);
    expect(outbound.expects_reply).toBe("required");
    expect(
      new Set(
        session.requests
          .filter(({ path }) => path === "/v1/interests/subscribe")
          .map(({ body }) => body.session_id)
      )
    ).toEqual(new Set([session.sid]));
    if (!supported) {
      expect(identity.session_id).toBe(session.sid);
      sent.reply([text("I sent the question.")]);
      const parent = await session.nextTurn(
        "the parent sees the legacy task result",
        (turn) => !childTurn(turn)
      );
      parent.reply([text("Done.")]);
      return;
    }
    expect(identity.session_id).not.toBe(session.sid);

    await peer.agentFrame(outbound);
    const received = await peer.nextTurn("the peer reads the question");
    expect(conversation(received.request)).toContain(question);
    const questionCard = (await peer.cardEntries()).find((line) => line.includes(question));
    if (questionCard === undefined) throw new Error("the peer did not persist the question");
    const { content } = z.object({ content: z.string() }).parse(JSON.parse(questionCard));
    const { envoy } = z
      .object({
        envoy: z.object({
          reply_with: z.object({
            tool: z.literal("envoy_send"),
            args: z.object({ session_id: z.string(), in_reply_to: z.string() }),
          }),
        }),
      })
      .parse(decode(content));
    if (parked) {
      sent.reply([text("I sent the question and will wait for the reply.")]);
      if (parkedWorker && workerSessionId === undefined) {
        throw new Error("the thread probe did not identify the worker session");
      }
      const marker = path.join(
        session.root,
        parkedWorker && workerSessionId !== undefined
          ? `parked-agent-${encodeURIComponent(workerSessionId)}`
          : "parked-agent"
      );
      await session.until(`Oh My Pi to park the waiting worker (${marker})`, async () =>
        (await Bun.file(marker).exists()) ? true : undefined
      );
    }
    received.reply([tool(envoy.reply_with.tool, { ...envoy.reply_with.args, message: answer })]);
    const answered = await peer.nextTurn("the peer reads the reply confirmation");
    const inbound = peer.agentSends.find((event) => event.payload === answer);
    if (inbound === undefined) throw new Error(newestMessage(answered.request.body));
    expect(inbound.in_reply_to).toBe(outbound.event_id);
    expect(inbound.topic).not.toBe(`notifications.agent.${session.sid}`);
    expect(inbound.topic).toBe(`notifications.agent.${outbound.source_session}`);
    if (workerSessionId !== undefined) {
      expect(workerSessionId).not.toBe(session.sid);
      await session.expectNoNativeRelay(workerSessionId);
      await session.expectNoNativeRelay(identity.session_id);
      const nativeRegistrations = session.requests
        .filter(({ path }) => path === "/v1/interests/subscribe")
        .map(({ body }) =>
          z
            .object({
              session_id: z.string().min(1),
              client_instance_id: z.string().min(1),
              delivery: z.object({ consumer: z.literal(true), epoch: z.string().min(1) }),
            })
            .parse(body)
        );
      expect(new Set(nativeRegistrations.map(({ session_id }) => session_id))).toEqual(
        new Set([session.sid])
      );
      expect(
        new Set(nativeRegistrations.map(({ client_instance_id }) => client_instance_id)).size
      ).toBe(1);
    }
    answered.reply([text("I sent the reply.")]);

    await session.agentFrame(inbound);
    if (!parked) sent.reply([text("I sent the question.")]);
    const delivered = await session.nextTurn("the worker reads the reply", childTurn);
    expect(conversation(delivered.request)).toContain(answer);
    if (parkedWorker) {
      if (workerSessionId === undefined) {
        throw new Error("the worker's original session id was not recorded");
      }
      delivered.reply([call("fixture_task_thread", {})]);
      const revived = await session.nextTurn(
        "the revived worker reports its session id",
        childTurn
      );
      const probe = toolResultsIn(revived.request).at(-1);
      if (probe === undefined || probe.is_error) {
        throw new Error(newestMessage(revived.request.body));
      }
      expect(
        z.object({ sessionId: z.string().min(1) }).parse(JSON.parse(probe.text)).sessionId
      ).toBe(workerSessionId);
      revived.reply([text("I received the reply.")]);
    } else {
      delivered.reply([text("I received the reply.")]);
    }

    const parent = await session.nextTurn("the parent sees the task result", parentTurn);
    expect(conversation(parent.request)).not.toContain(answer);
    parent.reply([sessionTool("envoy_inbox", {})]);
    const inbox = await session.nextTurn("the parent reads its Envoy inbox", parentTurn);
    const parentInbox = toolResultsIn(inbox.request).at(-1);
    expect(parentInbox?.is_error).toBe(false);
    expect(z.array(z.unknown()).parse(JSON.parse(parentInbox?.text ?? "null"))).toEqual([]);
    const parentDone = `The parent finished its inbox check. ${randomUUID()}`;
    inbox.reply([text(workerThread ? parentDone : "Done.")]);
    expect(await session.cardEntries()).not.toContainEqual(expect.stringContaining(answer));
    if (workerThread) {
      const journal = await session.until(
        "the parent's inbox-check turn to reach its journal",
        async () => {
          const recorded = JSON.stringify(await session.journal());
          return recorded.includes(parentDone) ? recorded : undefined;
        }
      );
      expect(journal).not.toContain(answer);
      expect(
        session.turns.filter((turn) => conversation(turn.request).includes(answer)).every(childTurn)
      ).toBe(true);
    }
  });
}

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

    const request = await probe(session, next.index + 1);
    expect(conversation(request)).not.toMatch(WAKE_TEXT);
  }
);

type Hold = "model request" | "tool call";

async function interruptedCardsStartATurn(
  abort: "abort" | "abort_and_restore_queue",
  hold: Hold
): Promise<void> {
  const session = await startSession();
  await session.command({ type: "prompt", message: `Start case b, ${abort} during a ${hold}.` });
  const first = await session.nextTurn("the first model request");
  if (hold === "tool call") {
    const started = path.join(session.root, "tool-started");
    const release = path.join(session.root, "tool-release");
    cleanup.push(() => writeFile(release, ""));
    first.reply([
      call("bash", {
        command: `touch ${shellQuote(started)}; while [ ! -e ${shellQuote(release)} ]; do sleep 0.1; done; echo released`,
      }),
    ]);
    await session.until("the blocking tool call to start", async () =>
      (await Bun.file(started).exists()) ? true : undefined
    );
  }

  const cards = [await session.card("b1"), await session.card("b2"), await session.card("b3")];
  await session.command({ type: abort });

  const woken = await session.nextTurn("the turn the queued cards start after the interrupt");
  for (const card of cards) expect(conversation(woken.request)).toContain(card);
  woken.reply([text("Read the three cards.")]);
  await session.settled();
  expect(session.turns.length).toBe(woken.index + 1);
  const entries = await session.cardEntries();
  for (const card of cards) {
    expect(entries.filter((entry) => entry.includes(card))).toHaveLength(1);
  }
}

for (const abort of ["abort", "abort_and_restore_queue"] as const) {
  for (const hold of ["model request", "tool call"] as const) {
    test.skipIf(skip)(
      `an RPC ${abort} during a held ${hold} leaves the three queued cards a turn of their own at once`,
      () => interruptedCardsStartATurn(abort, hold)
    );
  }
}

test.skipIf(skip)(
  "a card sent while a prompt is set up gets the host's own turn when an interrupt follows, and the plugin adds no wake",
  async () => {
    const session = await startSession({ holdSetup: true });
    await session.command({ type: "prompt", message: "Start case e." });
    await session.setupHeld();
    const card = await session.card("e1");
    expect((await session.state()).isSettled).toBe(false);
    const agentStarted = (): boolean =>
      session.frames.some((frame) => "type" in frame && frame.type === "agent_start");
    expect(agentStarted()).toBe(false);
    await session.command({ type: "abort" });
    session.releaseSetup();

    const woken = await session.nextTurn("the turn the card starts after the interrupt");
    expect(woken.index).toBe(0);
    expect(conversation(woken.request)).toContain(card);
    expect(conversation(woken.request)).not.toMatch(WAKE_TEXT);
    woken.reply([text("Read the card.")]);
    const request = await probe(session, woken.index + 1);
    expect(conversation(request)).not.toMatch(WAKE_TEXT);
    const entries = await session.cardEntries();
    expect(entries.filter((entry) => entry.includes(card))).toHaveLength(1);
  }
);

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
    await session.command({ type: "abort" });
    await session.settled();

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

    let woken = await session.nextTurn("the turn the folded card got");
    while (isSummarization(woken.request)) {
      woken.reply([text("The conversation so far.")]);
      woken = await session.nextTurn("the turn the folded card got");
    }
    expect(conversation(woken.request)).toContain(late);
    const startedBy = newestMessage(woken.request.body);
    expect(WAKE_TEXT.test(startedBy) || startedBy.includes(late)).toBe(true);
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

const CardEntrySchema = z.object({
  type: z.literal("custom_message"),
  customType: z.literal("envoy-message"),
  details: z.object({ handOver: z.string() }),
});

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

test.skipIf(skip)(
  "a late BTW is written as an inert card, and its hand-over state reaches the file",
  async () => {
    const session = await startSession();
    await session.settled();
    const btw = await session.lateBtw("i1");

    await probe(session, 0);

    const written = (await session.cardEntries()).filter((entry) => entry.includes(btw));
    expect(written).toHaveLength(1);
    expect(CardEntrySchema.parse(JSON.parse(written[0] as string)).details.handOver).toBe("inert");
  }
);

test.skipIf(skip)(
  "cards that reach an idle session together are all read by the second step, each once, in order",
  async () => {
    const session = await startSession();
    const first = await session.card("f0");
    const woken = await session.nextTurn("the turn the first idle card's wake started");
    expect(conversation(woken.request)).toContain(first);
    woken.reply([text("Read the first card.")]);
    await session.settled();

    const labels = ["f1", "f2", "f3", "f4", "f5", "f6"];
    const cards = await Promise.all(labels.map((label) => session.card(label)));
    const started = await session.nextTurn("the turn the burst started");
    started.reply([call("read", { path: "." })]);
    const next = await session.nextTurn("the run's second model request");

    const messages = conversation(next.request);
    let previous = -1;
    for (const card of cards) {
      expect(messages.split(card)).toHaveLength(2);
      expect(messages.indexOf(card)).toBeGreaterThan(previous);
      previous = messages.indexOf(card);
    }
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

test.skipIf(skip)("a card that arrives while the session starts holds no RPC input", async () => {
  const session = await startSession({ holdStartup: true });
  const cards = [await session.card("s1"), await session.card("s2")];
  const endedBeforeTheAnswer = await settled(
    "get_state written while the startup is held",
    session.state().then(() => session.startupEnded())
  );
  if (endedBeforeTheAnswer !== undefined) {
    throw new Error(
      `get_state was answered only once the held startup had ended: ${endedBeforeTheAnswer}`
    );
  }
  expect(session.startupEnded(), "the held startup ended before the row released it").toBe(
    undefined
  );
  expect(session.turns).toHaveLength(0);
  session.releaseStartup();

  const woken = await session.nextTurn("the turn the startup cards' wake started");
  expect(session.startupEnded(), "what ended the held startup").toBe("the row released it");
  await settled("get_state written while the turn is held", session.state());

  const messages = conversation(woken.request);
  expect(
    cards.filter((card) => !messages.includes(card)),
    "the startup cards the wake's turn did not read: a turn that misses one started before it " +
      "arrived, so the host's startup ended before the row released it"
  ).toEqual([]);
  expect(newestMessage(woken.request.body)).toMatch(WAKE_TEXT);
  woken.reply([text("Read the startup cards.")]);
  await probe(session, woken.index + 1);
});

function servedFor(turn: Turn): Served {
  if (turn.served === undefined) {
    throw new Error(`request ${turn.index + 1} reached the stand-in before any answers response`);
  }
  return turn.served;
}

function gatedAt(turn: Turn, untaken: Iterable<string> = []): Set<string> {
  return new Set([...untaken, ...newInputIds(turn.request, servedFor(turn).response)]);
}

class ListChecks {
  readonly #history = new ListHistory();
  readonly #stages: {
    readonly stage: string;
    readonly request: number;
    readonly read: string;
    readonly gated: readonly string[];
    readonly carried: readonly string[];
    readonly expected: readonly string[];
  }[] = [];

  record(turn: Turn, gated: ReadonlySet<string>, stage: string): readonly string[] {
    const served = servedFor(turn);
    const carried = listBlocks(turn.request);
    this.#stages.push({
      stage,
      request: turn.index + 1,
      read: `${new Date(served.at).toISOString()}${served.asOf === undefined ? "" : ` at the cut ${served.asOf}`}`,
      gated: [...gated],
      carried,
      expected: this.#history.carried(served, gated),
    });
    return carried;
  }

  settle(): void {
    expect(
      this.#stages.filter((each) => !Bun.deepEquals(each.carried, each.expected)),
      "the stages whose lists are not main's lists of the same responses with only the gated messages left out"
    ).toEqual([]);
  }
}

function preservedItems(sid: string, now: number): RouteItem[] {
  return [
    messageItem(sid, personMessage("ISSUE", "untargeted"), 5, { onIssue: true, now }),
    commentItem(10, { now }),
    answerItem(20, now),
    replyItem(30, now),
    commandItem(
      sid,
      { id: randomUUID(), body: `!printf ${randomUUID().slice(0, 8)}` },
      40,
      "ran",
      now
    ),
  ];
}

function withoutItems(response: RouteResponse, ids: readonly string[]): RouteResponse {
  return {
    ...response,
    items: response.items.filter((item) => !ids.includes(item.id)),
    total: response.total - ids.length,
  };
}

function background(
  sid: string,
  now: number,
  recorded: RecordedAnswers | undefined,
  driven: readonly string[] = []
): { readonly items: RouteItem[]; readonly untaken: readonly string[] } {
  if (recorded === undefined) return { items: preservedItems(sid, now), untaken: [] };
  const items = forSession(recorded.head, sid).items.filter((item) => !driven.includes(item.id));
  return {
    items: newestFirst([...items, commentItem(10, { now }), answerItem(20, now)]),
    untaken: items.filter(waitsForATake).map((item) => item.id),
  };
}

function drivenItem(
  sid: string,
  recorded: RecordedAnswers | undefined,
  name: string,
  built: () => RouteItem
): RouteItem {
  if (recorded === undefined) return built();
  const { id } = recordedItem(recorded, name);
  return forSession(recorded.head, sid).items.find((item) => item.id === id) as RouteItem;
}

async function queuedInOrder(session: CardSession, texts: readonly string[]): Promise<void> {
  await session.until(`${texts.join(", then ")} in the host's steering queue`, async () => {
    const queued = (await session.state()).queuedMessages.steering;
    const places = texts.map((each) => queued.findIndex((chip) => chip.includes(each)));
    return places.every(
      (place, index) => place !== -1 && (index === 0 || place > (places[index - 1] ?? -1))
    )
      ? true
      : undefined;
  });
}

test.skipIf(skip)(
  "a person's Send that waits in the steering queue, and an Aside sent beside it, are in no list before the session takes each, and in every list after",
  async () => {
    const session = await startSession();
    const sid = session.sid;
    const now = Date.now();
    const recorded = await recordedAnswers();
    const sendItem = drivenItem(sid, recorded, "a direct Send", () =>
      messageItem(sid, personMessage("SEND", "g"), 0.1, { targeted: true, now })
    );
    const send = messageOf(sendItem);
    const aside = personMessage("ASIDE", "g");
    const rest = background(sid, now, recorded, [send.id]);
    const capped = cappedTail(
      newestFirst([messageItem(sid, aside, 0, { targeted: true, now }), sendItem, ...rest.items]),
      [send.id, aside.id],
      now
    );
    const delivered = routeResponse(sid, capped.items, { unsent: capped.unsent, now });
    const lists = new ListChecks();
    session.answers(withoutItems(delivered, [send.id, aside.id]));
    await session.command({ type: "prompt", message: "Start case g." });
    const first = await session.nextTurn("the first model request");
    lists.record(
      first,
      gatedAt(first, rest.untaken),
      "the request before the Send and the Aside exist"
    );

    const steer = `STEER-${randomUUID().slice(0, 8)}`;
    await session.command({ type: "steer", message: steer });
    await session.send("g", send);
    await session.send("g-aside", aside, { mode: "aside" });
    session.answers(delivered);
    await queuedInOrder(session, [steer, send.body]);
    first.reply([call("read", { path: "." })]);

    const second = await session.nextTurn("the request that takes the steer");
    expect(newInput(second.request)).toContain(steer);
    expect(carriesAsNewInput(second.request, send.body)).toBe(false);
    expect(
      (await session.state()).queuedMessages.steering.some((chip) => chip.includes(send.body)),
      "the Send still waits in the steering queue"
    ).toBe(true);
    lists.record(
      second,
      gatedAt(second, [...rest.untaken, send.id, aside.id]),
      "the request that takes the steer, the Send still in the queue"
    );
    second.reply([call("read", { path: "." })]);

    const third = await session.nextTurn("the request that takes the Send");
    expect(carriesAsNewInput(third.request, send.body)).toBe(true);
    const asideTaker = [second, third].find((turn) => carriesAsNewInput(turn.request, aside.body));
    if (asideTaker === undefined) {
      throw new Error("neither the steer's request nor the Send's carried the Aside as new input");
    }
    lists.record(
      third,
      gatedAt(third, rest.untaken),
      "the request that carries the Send as its new input"
    );
    third.reply([call("read", { path: "." })]);

    const fourth = await session.nextTurn("the request after the session's reply to the Send");
    expect(carriesAsNewInput(fourth.request, send.body)).toBe(false);
    const carried = lists.record(
      fourth,
      gatedAt(fourth, rest.untaken),
      "the request after both takes"
    );
    fourth.reply([text("Read the Send and the Aside.")]);
    await session.settled();
    lists.settle();
    expect(carried.join("\n"), "the lists after both takes").toContain(`Direct message ${send.id}`);
    expect(carried.join("\n"), "the lists after both takes").toContain(aside.body);

    const journal = await session.journal();
    const sent = answersSent(journal);
    for (const message of [send, aside]) {
      const taken = entriesWhere(journal, userMessageTagged(message.id));
      expect(
        taken,
        `the typed turn of ${message.id}: ${journalEvidence(journal, [message.id])}`
      ).toHaveLength(1);
      const at = taken[0]?.index ?? -1;
      const names = (blocks: readonly string[]): boolean =>
        blocks.some((block) => block.includes(`Direct message ${message.id}`));
      expect(
        sent.filter((list) => list.index < at && names(list.blocks)).map((list) => list.id),
        `the lists recorded before entry #${at}, the take of ${message.id}, that name it`
      ).toEqual([]);
      expect(
        sent.some((list) => list.index > at && names(list.blocks)),
        `a list recorded after entry #${at}, the take of ${message.id}, names it`
      ).toBe(true);
    }
  }
);

test.skipIf(skip)(
  "a Send and a message on an issue whose frames have not reached the session when it resumes are in no list until it takes each",
  async () => {
    const session = await startSession();
    const sid = session.sid;
    const now = Date.now();
    const recorded = await recordedAnswers();
    const sendItem = drivenItem(sid, recorded, "a direct Send", () =>
      messageItem(sid, personMessage("SEND", "h2"), 2, { targeted: true, now })
    );
    const cardItem = drivenItem(
      sid,
      recorded,
      "a message on the routed issue sent to the session",
      () =>
        messageItem(sid, personMessage("ISSUE", "h3"), 1, { onIssue: true, targeted: true, now })
    );
    const send = messageOf(sendItem);
    const onIssue = messageOf(cardItem);
    const issueKey = cardItem.owner?.issue?.key ?? ISSUE.key;
    const rest = background(sid, now, recorded, [send.id, onIssue.id]);
    const capped = cappedTail(
      newestFirst([cardItem, sendItem, ...rest.items]),
      [send.id, onIssue.id],
      now
    );
    const stored = routeResponse(sid, capped.items, { unsent: capped.unsent, now });
    const lists = new ListChecks();
    session.answers(withoutItems(stored, [send.id, onIssue.id]));
    await session.command({ type: "prompt", message: "Start case h." });
    const first = await session.nextTurn("the first life's model request");
    lists.record(first, gatedAt(first, rest.untaken), "the first life's request");
    first.reply([text("Answered case h.")]);
    await session.settled();

    const storedAt = new Date().toISOString();
    session.answers(stored);
    await session.restart();
    expect(session.sid, "the session id the resumed process registered").toBe(sid);

    await session.command({ type: "prompt", message: "Resumed case h." });
    const resumed = await session.nextTurn("the resumed process's first model request");
    expect(JSON.stringify(resumed.request.body.messages)).toContain("Start case h.");
    expect(JSON.stringify(resumed.request.body.messages)).toContain("Answered case h.");
    for (const message of [send, onIssue]) {
      expect(
        carriesAsNewInput(resumed.request, message.body),
        `the resumed process's first request carries ${message.id}, whose frame it has not got`
      ).toBe(false);
    }
    lists.record(
      resumed,
      gatedAt(resumed, [...rest.untaken, send.id, onIssue.id]),
      "the resumed process's first request, both frames held"
    );
    resumed.reply([text("Answered the resumed prompt.")]);
    await session.settled();

    await session.send("h2", send, { storedAt });
    const sendTurn = await session.nextTurn("the turn the Send started");
    expect(carriesAsNewInput(sendTurn.request, send.body)).toBe(true);
    lists.record(
      sendTurn,
      gatedAt(sendTurn, [...rest.untaken, onIssue.id]),
      "the request that carries the Send as its new input"
    );
    await session.issueMessage("h3", onIssue, { storedAt, issueKey });
    sendTurn.reply([call("read", { path: "." })]);
    let taking = await session.nextTurn("the request after the Send's turn");
    for (let step = 1; ; step += 1) {
      const tookCard = carriesAsNewInput(taking.request, onIssue.body);
      lists.record(
        taking,
        gatedAt(taking, tookCard ? rest.untaken : [...rest.untaken, onIssue.id]),
        `step ${step} after the Send's turn${tookCard ? ", which carries the card as its new input" : ""}`
      );
      if (tookCard) break;
      if (step === 3) {
        throw new Error(`none of the ${step} requests after the Send's turn took the card`);
      }
      taking.reply([call("read", { path: "." })]);
      taking = await session.nextTurn("a later step of the run, until one takes the card");
    }
    taking.reply([call("read", { path: "." })]);

    const after = await session.nextTurn("the request after the session's reply to the card");
    const carried = lists.record(
      after,
      gatedAt(after, rest.untaken),
      "the request after both takes"
    );
    after.reply([text("Read the Send and the message on the issue.")]);
    await session.settled();
    lists.settle();
    expect(carried.join("\n"), "the lists after both takes").toContain(`Direct message ${send.id}`);
    expect(carried.join("\n"), "the lists after both takes").toContain(`/message/${onIssue.id}`);

    expect((await session.state()).sessionFile).toContain(sid);
    const journal = await session.journal();
    expect(
      entriesWhere(journal, userMessageTagged(send.id)),
      `the Send's typed turn: ${journalEvidence(journal, [send.id])}`
    ).toHaveLength(1);
    expect(
      entriesWhere(journal, cardNaming(onIssue.id)),
      `the card of the message on the issue: ${journalEvidence(journal, [onIssue.id])}`
    ).toHaveLength(1);
  }
);

test.skipIf(skip)(
  "a session the release before left keeps a handled-but-untaken Send and a command with no known outcome out of its first list, and its taken messages and ended commands in it",
  async () => {
    const session = await startSession({ plugin: "none", mainRecords: true });
    const recorded = await recordedAnswers();
    const role = (name: string, built: PersonMessage): PersonMessage =>
      recorded === undefined ? built : messageOf(recordedItem(recorded, name));
    const command = (outcome: string): PersonMessage => ({
      id: randomUUID(),
      body: `!printf ${outcome}-${randomUUID().slice(0, 8)}`,
    });
    const handledOnly = personMessage("SEND", "handled");
    const typed = role("a direct Send", personMessage("SEND", "typed"));
    const carded = role(
      "a message on the routed issue sent to the session",
      personMessage("ISSUE", "carded")
    );
    const ran = role("a command that ran", command("ran"));
    const refused = role("a command the session refused", command("refused"));
    const notSent = role("a command the session did not send", command("not-sent"));
    const notKnown = role("a command still running, its notice posted", command("not-known"));
    const commands = [ran, refused, notSent, notKnown];
    for (const { id } of [handledOnly, typed, ...commands]) {
      await session.command({
        type: "prompt",
        message: `/main-handled-attempt ${JSON.stringify({ id })}`,
      });
    }
    await session.command({
      type: "prompt",
      message: `/main-typed-turn ${JSON.stringify({ id: typed.id, body: typed.body })}`,
    });
    const typedTurn = await session.nextTurn("the typed turn the plugin at main sent");
    expect(newestMessage(typedTurn.request.body)).toContain(typed.body);
    typedTurn.reply([text("Read the typed turn.")]);
    await session.settled();
    await session.command({
      type: "prompt",
      message: `/main-card ${JSON.stringify({ id: carded.id, content: `A message on an issue: ${carded.body}` })}`,
    });
    const cardTurn = await session.nextTurn("the turn the card of the plugin at main started");
    expect(JSON.stringify(cardTurn.request.body.messages)).toContain(carded.body);
    cardTurn.reply([text("Read the card.")]);
    await session.settled();
    const left = await session.journal();
    const ids = [handledOnly.id, typed.id, carded.id, ...commands.map(({ id }) => id)];
    for (const { id } of [handledOnly, typed, ...commands]) {
      expect(
        entriesWhere(left, handledAttemptNaming(id)),
        `the handled attempt of ${id}`
      ).toHaveLength(1);
    }
    expect(
      entriesWhere(left, userMessageTagged(typed.id)),
      `the typed turn: ${journalEvidence(left, ids)}`
    ).toHaveLength(1);
    expect(
      entriesWhere(left, cardNaming(carded.id)),
      `the card: ${journalEvidence(left, ids)}`
    ).toHaveLength(1);
    expect(
      entriesWhere(
        left,
        (entry) => userMessageTagged(handledOnly.id)(entry) || cardNaming(handledOnly.id)(entry)
      ),
      "a message the host wrote for the handled Send"
    ).toEqual([]);

    await session.restart();
    const sid = session.sid;
    const now = Date.now();
    const rolled = [
      messageItem(sid, handledOnly, 130, { targeted: true, now }),
      drivenItem(sid, recorded, "a message on the routed issue sent to the session", () =>
        messageItem(sid, carded, 135, { onIssue: true, targeted: true, now })
      ),
      drivenItem(sid, recorded, "a direct Send", () =>
        messageItem(sid, typed, 140, { targeted: true, now })
      ),
      drivenItem(sid, recorded, "a command that ran", () => commandItem(sid, ran, 145, "ran", now)),
      drivenItem(sid, recorded, "a command the session refused", () =>
        commandItem(sid, refused, 150, "refused", now)
      ),
      drivenItem(sid, recorded, "a command the session did not send", () =>
        commandItem(sid, notSent, 155, "not_sent", now)
      ),
      drivenItem(sid, recorded, "a command still running, its notice posted", () =>
        commandItem(sid, notKnown, 160, "not_known", now)
      ),
    ];
    const rest = background(sid, now - 3 * 60 * MINUTE, recorded, ids);
    const items = newestFirst([...rolled, ...rest.items]);
    const newest = Math.max(...items.map((item) => Date.parse(item.at)));
    const cut = Math.floor(newest + (now - newest) / 2);
    expect(
      items.filter((item) => Date.parse(item.at) >= cut).map((item) => item.id),
      "rows newer than the cut the last stage reads at"
    ).toEqual([]);
    const untaken = [handledOnly.id, notKnown.id, ...rest.untaken];
    const lists = new ListChecks();
    session.answers(routeResponse(sid, items, { now }));
    await session.command({ type: "prompt", message: "The first prompt under this release." });
    const first = await session.nextTurn("the resumed session's first model request");
    const firstList =
      lists.record(first, gatedAt(first, untaken), "the first list under this release").at(-1) ??
      "";
    first.reply([text("Answered the first prompt.")]);
    await session.settled();

    const older = commentItem(72 * 60 + (now - cut) / 2 / MINUTE, {
      relation: "mentioned_you",
      now,
    });
    session.answers(
      routeResponse(sid, [...items, older], { now: cut }),
      new Date(cut).toISOString().replace(/Z$/, "000Z")
    );
    await session.command({ type: "prompt", message: "A prompt read at the cut." });
    const atCut = await session.nextTurn("the request whose list is read at the cut");
    const cutList =
      lists.record(atCut, gatedAt(atCut, untaken), "the list read at a cut").at(-1) ?? "";
    atCut.reply([text("Answered at the cut.")]);
    await session.settled();
    lists.settle();
    for (const kept of [typed, carded, ran, refused, notSent]) {
      expect(
        firstList,
        "the first list keeps what the session took under the release before"
      ).toContain(kept.id);
    }
    for (const out of [handledOnly, notKnown]) {
      expect(firstList, "the first list holds a message no record shows taken").not.toContain(
        out.id
      );
    }
    expect(cutList, "the list at the cut holds the item its window holds").toContain(older.text);
  }
);

test.skipIf(skip)(
  "a list served without the targeted field reaches the model as main carries it, an untaken Send in it",
  async () => {
    const session = await startSession();
    const sid = session.sid;
    const now = Date.now();
    const recorded = await recordedAnswers();
    const sendItem = drivenItem(sid, recorded, "a direct Send", () =>
      messageItem(sid, personMessage("SEND", "old-dispatch"), 1, { targeted: true, now })
    );
    const runningItem = drivenItem(
      sid,
      recorded,
      "a command still running, its notice posted",
      () =>
        commandItem(
          sid,
          { id: randomUUID(), body: `!sleep 60 # ${randomUUID().slice(0, 8)}` },
          2,
          "not_known",
          now
        )
    );
    const response =
      recorded === undefined
        ? withoutTargeted(
            routeResponse(sid, [sendItem, runningItem, ...preservedItems(sid, now)], { now })
          )
        : forSession(recorded.main ?? withoutTargeted(recorded.head), sid);
    expect(targetedIds(response).size, "the served response's targeted messages").toBe(0);
    const lists = new ListChecks();
    session.answers(response);
    await session.command({ type: "prompt", message: "Start case o." });
    const first = await session.nextTurn("the first model request");
    const carried = lists.record(first, new Set(), "a list served with no targeted field").at(-1);
    first.reply([text("Answered case o.")]);
    await session.settled();
    lists.settle();
    expect(carried).toContain(`Direct message ${sendItem.id}`);
    expect(carried).toContain(`Command history ${runningItem.id}`);
  }
);

test.skipIf(skip)(
  "a Send a host without typed input takes as plain text is in no list until its turn, and in the lists after it",
  async () => {
    const session = await startSession({ plugin: "untyped" });
    const sid = session.sid;
    const registration = session.requests.find(
      (request) => request.path === "/v1/interests/subscribe" && request.body.session_id === sid
    );
    expect(registration?.body.capabilities).toBeArray();
    expect(registration?.body.capabilities).not.toContain(SHELL_INPUT_CAPABILITY);
    const now = Date.now();
    const recorded = await recordedAnswers();
    const sendItem = drivenItem(sid, recorded, "a direct Send", () =>
      messageItem(sid, personMessage("SEND", "text"), 0, { targeted: true, now })
    );
    const send = messageOf(sendItem);
    const rest = background(sid, now, recorded, [send.id]);
    const delivered = routeResponse(sid, newestFirst([sendItem, ...rest.items]), { now });
    const lists = new ListChecks();
    session.answers(withoutItems(delivered, [send.id]));
    await session.command({ type: "prompt", message: "Start case t." });
    const first = await session.nextTurn("the first model request");
    lists.record(first, gatedAt(first, rest.untaken), "the request before the Send");
    first.reply([text("Answered case t.")]);
    await session.settled();

    await session.send("text", send);
    session.answers(delivered);
    const turn = await session.nextTurn("the turn the plain-text Send started");
    expect(carriesAsNewInput(turn.request, send.body)).toBe(true);
    lists.record(
      turn,
      gatedAt(turn, rest.untaken),
      "the request that carries the plain-text Send as its new input"
    );
    turn.reply([text("Read the plain-text Send.")]);
    await session.settled();

    await session.command({ type: "prompt", message: "After the plain-text Send." });
    const after = await session.nextTurn("the request after the plain-text Send's turn");
    const newest = lists
      .record(after, gatedAt(after, rest.untaken), "the request after the take")
      .at(-1);
    after.reply([text("Read it.")]);
    await session.settled();
    lists.settle();
    expect(newest, "the newest list after the plain-text take").toContain(
      `Direct message ${send.id}`
    );

    const journal = await session.journal();
    expect(
      entriesWhere(journal, userMessageUntagged(send.body)),
      `the plain-text turn, with no tag: ${journalEvidence(journal, [send.id])}`
    ).toHaveLength(1);
    expect(entriesWhere(journal, userMessageTagged(send.id)), "a typed turn of the Send").toEqual(
      []
    );
    expect(
      entriesWhere(journal, takeRecordNaming(send.id)).length,
      `the plugin's take record of the plain-text Send: ${journalEvidence(journal, [send.id])}`
    ).toBeGreaterThan(0);
  }
);

test.skipIf(skip)(
  "a command Send is in no list while it runs, and in the lists after its final reply: `!` and `/` by the outcome Dispatch stored, and one that ended with no outcome by its take record",
  async () => {
    const session = await startSession();
    const sid = session.sid;
    const started = path.join(session.root, "shell-started");
    const release = path.join(session.root, "shell-release");
    cleanup.push(() => writeFile(release, ""));
    const printed = `SHELL-${randomUUID().slice(0, 8)}`;
    const shell: PersonMessage = {
      id: randomUUID(),
      body: `!touch '${started}'; while [ ! -e '${release}' ]; do sleep 0.1; done; echo ${printed}`,
    };
    const refused: PersonMessage = {
      id: randomUUID(),
      body: `/model qzx-${randomUUID().slice(0, 8)}`,
    };
    const ended: PersonMessage = {
      id: randomUUID(),
      body: `/effort qzx-${randomUUID().slice(0, 8)}`,
    };
    const now = Date.now();
    const rest = background(sid, now, await recordedAnswers());
    const preserved = rest.items;
    const lists = new ListChecks();
    session.answers(routeResponse(sid, preserved, { now }));
    await session.command({ type: "prompt", message: "Start case c." });
    const first = await session.nextTurn("the first model request");
    lists.record(first, gatedAt(first, rest.untaken), "the request before the commands");
    first.reply([text("Answered case c.")]);
    await session.settled();

    await session.send("shell", shell);
    let shellItem = commandItem(sid, shell, 3, "not_known", now);
    session.answers(routeResponse(sid, newestFirst([shellItem, ...preserved]), { now }));
    await session.until("the `!` command to start", async () =>
      (await Bun.file(started).exists()) ? true : undefined
    );
    await session.command({ type: "prompt", message: "While the command runs." });
    const running = await session.nextTurn("a request while the `!` command runs");
    expect(session.replied(shell.id), "a reply to the `!` command while it runs").toBe(false);
    lists.record(
      running,
      gatedAt(running, [...rest.untaken, shell.id]),
      "a request while the `!` command runs"
    );
    running.reply([text("The command still runs.")]);
    await session.settled();
    const whileRunning = await session.journal();
    expect(
      entriesWhere(
        whileRunning,
        (entry) => takeRecordNaming(shell.id)(entry) || cardNaming(shell.id)(entry)
      ),
      "a take of the `!` command while it runs"
    ).toEqual([]);

    await writeFile(release, "");
    const shellReply = await session.reply(shell.id, "the `!` command's final reply");
    expect(shellReply.command_outcome).toBe("ran");
    expect(String(shellReply.body)).toContain(printed);
    shellItem = withOutcome(shellItem, "ran");
    await session.send("refused", refused);
    const refusedReply = await session.reply(refused.id, "the `/model` command's final reply");
    expect(refusedReply.command_outcome).toBe("refused");
    expect(String(refusedReply.body)).toStartWith("Unknown model: qzx-");
    await session.send("ended", ended);
    const endedReply = await session.reply(ended.id, "the `/effort` command's final reply");
    expect(endedReply.body).toBe("standin/standin-model has no adjustable thinking level.");
    expect("command_outcome" in endedReply, "an outcome on the `/effort` reply").toBe(false);

    session.answers(
      routeResponse(
        sid,
        newestFirst([
          commandItem(sid, ended, 1, "not_known", now),
          commandItem(sid, refused, 2, "refused", now),
          shellItem,
          ...preserved,
        ]),
        { now }
      )
    );
    await session.command({ type: "prompt", message: "After the commands." });
    const afterCommands = await session.nextTurn("the request after the commands' final replies");
    lists.record(
      afterCommands,
      gatedAt(afterCommands, rest.untaken),
      "the request after the commands' final replies"
    );
    afterCommands.reply([text("Read the commands.")]);
    await session.settled();
    await session.command({ type: "prompt", message: "Later." });
    const later = await session.nextTurn("a later request");
    const carried = lists.record(later, gatedAt(later, rest.untaken), "a later request");
    later.reply([text("Read them.")]);
    await session.settled();
    lists.settle();
    for (const { id } of [shell, refused, ended]) {
      expect(carried.join("\n"), "the lists after the commands ended").toContain(
        `Command history ${id}`
      );
    }

    const journal = await session.journal();
    expect(
      entriesWhere(journal, takeRecordNaming(ended.id)).length,
      `the take record of the command that ended with no outcome: ${journalEvidence(journal, [ended.id])}`
    ).toBeGreaterThan(0);
  }
);

test.skipIf(skip)(
  "a BTW is in no list while its side turn runs, and in the lists after its answer is posted",
  async () => {
    const session = await startSession();
    const sid = session.sid;
    const now = Date.now();
    const recorded = await recordedAnswers();
    const btwItem = drivenItem(sid, recorded, "a direct Send", () =>
      messageItem(sid, personMessage("BTW", "side"), 0, { targeted: true, now })
    );
    const btw = messageOf(btwItem);
    const rest = background(sid, now, recorded, [btw.id]);
    const preserved = rest.items;
    const main = (turn: Turn): boolean => !isSelfCheck(turn.request);
    const lists = new ListChecks();
    session.answers(routeResponse(sid, preserved, { now }));
    await session.command({ type: "prompt", message: "Start case b." });
    const first = await session.nextTurn("the first model request", main);
    lists.record(first, gatedAt(first, rest.untaken), "the request before the BTW");

    await session.btw("side", btw);
    session.answers(routeResponse(sid, newestFirst([btwItem, ...preserved]), { now }));
    const side = await session.nextTurn("the BTW's side turn", (turn) => isSelfCheck(turn.request));
    expect(newestMessage(side.request.body)).toContain(btw.body);
    first.reply([call("read", { path: "." })]);
    const during = await session.nextTurn(
      "the run's next request while the side turn is held",
      main
    );
    expect(session.replied(btw.id), "the BTW's answer, before its side turn ended").toBe(false);
    lists.record(
      during,
      gatedAt(during, [...rest.untaken, btw.id]),
      "a request while the BTW's side turn runs"
    );

    const answer = `BTW-ANSWER-${randomUUID().slice(0, 8)}`;
    side.reply([text(answer)]);
    expect((await session.reply(btw.id, "the BTW's answer on Dispatch")).body).toBe(answer);
    during.reply([text("Read the run.")]);
    await session.settled();
    await session.command({ type: "prompt", message: "After the BTW." });
    const after = await session.nextTurn("the request after the BTW's answer was posted", main);
    const newest = lists
      .record(after, gatedAt(after, rest.untaken), "the request after the BTW's answer was posted")
      .at(-1);
    after.reply([text("Read it.")]);
    await session.settled();
    lists.settle();
    expect(newest, "the newest list after the BTW's answer").toContain(`Direct message ${btw.id}`);

    const journal = await session.journal();
    expect(
      entriesWhere(journal, takeRecordNaming(btw.id)).length,
      `the take record of the BTW: ${journalEvidence(journal, [btw.id])}`
    ).toBeGreaterThan(0);
    expect(
      entriesWhere(
        journal,
        (entry) => userMessageTagged(btw.id)(entry) || cardNaming(btw.id)(entry)
      ),
      "a conversation message of the BTW, which enters none"
    ).toEqual([]);
  }
);

test.skipIf(skip)(
  "a `/` command that prints nothing posts no reply, and is in the lists after the host ran it, by its take record",
  async () => {
    const session = await startSession({ silentCommand: true });
    const sid = session.sid;
    const now = Date.now();
    const recorded = await recordedAnswers();
    const silentItem = drivenItem(sid, recorded, "a command accepted with no reply", () =>
      commandItem(sid, { id: randomUUID(), body: SILENT_COMMAND }, 1, "not_known", now)
    );
    const silent = messageOf(silentItem);
    expect(silent.body, "the words of the recorded command accepted with no reply").toBe(
      SILENT_COMMAND
    );
    expect(silentItem.command_outcome).toBe("not_known");
    const rest = background(sid, now, recorded, [silent.id]);
    const delivered = routeResponse(sid, newestFirst([silentItem, ...rest.items]), { now });
    const lists = new ListChecks();
    session.answers(withoutItems(delivered, [silent.id]));
    await session.command({ type: "prompt", message: "Start case s." });
    const first = await session.nextTurn("the first model request");
    lists.record(first, gatedAt(first, rest.untaken), "the request before the `/silent` command");
    first.reply([text("Answered case s.")]);
    await session.settled();

    const ran = silentRanFile(session.root);
    await session.send("silent", silent);
    session.answers(delivered);
    await session.until("the host to run the `/silent` command", async () =>
      (await Bun.file(ran).exists()) ? true : undefined
    );
    await session.settled();
    await session.command({ type: "prompt", message: "After the silent command." });
    const after = await session.nextTurn("the request after the `/silent` command ran");
    const newest =
      lists.record(after, gatedAt(after, rest.untaken), "the request after it ran").at(-1) ?? "";
    after.reply([text("Read it.")]);
    await session.settled();
    lists.settle();
    expect(newest, "the newest list after the command ran").toContain(
      `Command history ${silent.id}`
    );
    expect((await Bun.file(ran).text()).split("\n").filter((line) => line !== "")).toEqual(["ran"]);
    expect(session.replied(silent.id), "a reply to the command, which printed nothing").toBe(false);

    const journal = await session.journal();
    expect(
      entriesWhere(journal, takeRecordNaming(silent.id)).length,
      `the take record of the command that printed nothing: ${journalEvidence(journal, [silent.id])}`
    ).toBeGreaterThan(0);
    expect(
      entriesWhere(
        journal,
        (entry) => userMessageTagged(silent.id)(entry) || cardNaming(silent.id)(entry)
      ),
      "a conversation message of the command, which enters none"
    ).toEqual([]);
  }
);

test.skipIf(skip)(
  "a `/` command the host runs during a running turn is in no request of that turn while it runs, and in the lists after it ends",
  async () => {
    const session = await startSession({ heldCommand: true });
    const sid = session.sid;
    const now = Date.now();
    const files = heldFiles(session.root);
    const held: PersonMessage = { id: randomUUID(), body: HELD_COMMAND };
    const rest = background(sid, now, await recordedAnswers(), [held.id]);
    const delivered = routeResponse(
      sid,
      newestFirst([commandItem(sid, held, 1, "not_known", now), ...rest.items]),
      { now }
    );
    const lists = new ListChecks();
    session.answers(withoutItems(delivered, [held.id]));
    await writeFile(files.hold, "");
    cleanup.push(() => rm(files.hold, { force: true }));
    await session.command({ type: "prompt", message: "Start case h." });
    const first = await session.nextTurn("the running turn's first request");
    lists.record(first, gatedAt(first, rest.untaken), "the request before the hand-off");

    await session.send("held", held);
    session.answers(delivered);
    await session.until("the host to start the `/held` command during the turn", async () =>
      (await Bun.file(files.started).exists()) ? true : undefined
    );
    first.reply([call("read", { path: "." })]);
    const during = await session.nextTurn("the running turn's next request after the hand-off");
    expect(await Bun.file(files.ran).exists(), "the `/held` command ended before the request").toBe(
      false
    );
    lists.record(
      during,
      gatedAt(during, [...rest.untaken, held.id]),
      "the running turn's request while the command runs"
    );
    const whileRunning = await session.journal();
    during.reply([text("The command still runs.")]);

    await rm(files.hold, { force: true });
    await session.until("the host to end the `/held` command", async () =>
      (await Bun.file(files.ran).exists()) ? true : undefined
    );
    await session.until("the take record of the ended command", async () =>
      entriesWhere(await session.journal(), takeRecordNaming(held.id)).length > 0 ? true : undefined
    );
    await session.settled();
    await session.command({ type: "prompt", message: "After the command ended." });
    const after = await session.nextTurn("the request after the command ended");
    const newest =
      lists.record(after, gatedAt(after, rest.untaken), "the request after it ended").at(-1) ?? "";
    after.reply([text("Read it.")]);
    await session.settled();
    lists.settle();
    expect(newest, "the newest list after the command ended").toContain(
      `Command history ${held.id}`
    );
    expect(session.replied(held.id), "a reply to the command, which printed nothing").toBe(false);
    expect(
      entriesWhere(whileRunning, takeRecordNaming(held.id)),
      "a take record of the command while it ran"
    ).toEqual([]);
  }
);

const HELD_ROLE = "reviewer";

test.skipIf(skip)(
  "a person's Send to a role the session holds is in no list before the session takes its card, and in the lists after it",
  async () => {
    const session = await startSession();
    const sid = session.sid;
    const now = Date.now();
    const recorded = await recordedAnswers();
    const roleItem = drivenItem(sid, recorded, "a Send to the session's role on the issue", () =>
      messageItem(sid, personMessage("ROLE", "card"), 1, { onIssue: true, targeted: true, now })
    );
    const roleSend = messageOf(roleItem);
    const issueKey = roleItem.owner?.issue?.key ?? ISSUE.key;
    const rest = background(sid, now, recorded, [roleSend.id]);
    const delivered = routeResponse(sid, newestFirst([roleItem, ...rest.items]), { now });
    const lists = new ListChecks();
    session.answers(withoutItems(delivered, [roleSend.id]));
    await session.command({ type: "prompt", message: "Start case r." });
    const first = await session.nextTurn("the first model request");
    lists.record(first, gatedAt(first, rest.untaken), "the request before the role's Send exists");
    first.reply([text("Answered case r.")]);
    await session.settled();

    session.answers(delivered);
    await session.command({ type: "prompt", message: "While the role's Send waits." });
    const waiting = await session.nextTurn("a request while the role's Send's frame is held");
    expect(carriesAsNewInput(waiting.request, roleSend.body)).toBe(false);
    lists.record(
      waiting,
      gatedAt(waiting, [...rest.untaken, roleSend.id]),
      "a request while the role's Send's frame is held"
    );
    waiting.reply([text("Answered while it waits.")]);
    await session.settled();

    await session.issueMessage("role-card", roleSend, { issueKey, target: `role:${HELD_ROLE}` });
    const card = await session.nextTurn("the turn the role's card started");
    expect(carriesAsNewInput(card.request, roleSend.body)).toBe(true);
    lists.record(
      card,
      gatedAt(card, rest.untaken),
      "the request that carries the card as its new input"
    );
    card.reply([text("Read the role's Send.")]);
    await session.settled();

    await session.command({ type: "prompt", message: "After the role's card." });
    const after = await session.nextTurn("the request after the role's card");
    const newest =
      lists.record(after, gatedAt(after, rest.untaken), "the request after the card").at(-1) ?? "";
    after.reply([text("Read it.")]);
    await session.settled();
    lists.settle();
    expect(newest, "the newest list after the card").toContain(`/message/${roleSend.id}`);

    const journal = await session.journal();
    expect(
      entriesWhere(journal, cardNaming(roleSend.id)),
      `the card of the role's Send: ${journalEvidence(journal, [roleSend.id])}`
    ).toHaveLength(1);
    expect(entriesWhere(journal, userMessageTagged(roleSend.id)), "a typed turn of it").toEqual([]);
    expect(
      session.requests.filter((request) =>
        request.path.startsWith(`/api/v1/messages/${roleSend.id}/deliveries/`)
      ),
      "an accept of the role's Send as a turn of the user's own"
    ).toEqual([]);
  }
);

async function targetedPair(
  sid: string
): Promise<{ readonly head: RouteResponse; readonly main: RouteResponse }> {
  const recorded = await recordedAnswers();
  if (recorded !== undefined) {
    return {
      head: forSession(recorded.head, sid),
      main: forSession(recorded.main ?? withoutTargeted(recorded.head), sid),
    };
  }
  const now = Date.now();
  const head = routeResponse(
    sid,
    [
      messageItem(sid, personMessage("SEND", "waiting"), 0, { targeted: true, now }),
      commandItem(
        sid,
        { id: randomUUID(), body: `/model qzx-${randomUUID().slice(0, 8)}` },
        1,
        "refused",
        now
      ),
      commandItem(
        sid,
        { id: randomUUID(), body: `!printf ${randomUUID().slice(0, 8)}` },
        2,
        "not_sent",
        now
      ),
      ...preservedItems(sid, now),
    ],
    { now }
  );
  return { head, main: withoutTargeted(head) };
}

test.skipIf(skip)(
  "a plugin carries a response with the targeted field as main does but for the messages the field gates, and the same rows without it as main does",
  async () => {
    const marked = await startSession();
    const { head, main } = await targetedPair(marked.sid);
    marked.answers(head);
    await marked.command({ type: "prompt", message: "Start case m." });
    const markedTurn = await marked.nextTurn("the request on the response with the field");
    const markedLists = listBlocks(markedTurn.request);
    markedTurn.reply([text("Answered case m.")]);

    const unmarked = await startSession();
    unmarked.answers(main);
    await unmarked.command({ type: "prompt", message: "Start case m." });
    const unmarkedTurn = await unmarked.nextTurn("the request on the response without the field");
    const unmarkedLists = listBlocks(unmarkedTurn.request);
    unmarkedTurn.reply([text("Answered case m.")]);

    expect(unmarkedLists, "the list of the response without the field").toHaveLength(1);
    if (process.env.LEGION_TEST_PI_ENVOY_ENTRY !== undefined) {
      expect(markedLists, "the list of the response with the field").toEqual(unmarkedLists);
      return;
    }
    const waiting = new Set(head.items.filter(waitsForATake).map((item) => item.id));
    const unmarkedExpected = expectedListBlock(servedFor(unmarkedTurn), new Set());
    const markedExpected = expectedListBlock(servedFor(markedTurn), waiting);
    if (unmarkedExpected === undefined || markedExpected === undefined) {
      throw new Error("main renders no list for one of the two responses");
    }
    expect(unmarkedLists, "the list of the response without the field").toEqual([unmarkedExpected]);
    expect(
      markedLists,
      `the list of the response with the field, [${[...waiting].join(", ")}] left out`
    ).toEqual([markedExpected]);
  }
);
