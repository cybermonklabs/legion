import { Database } from "bun:sqlite";
import { afterEach, expect, test } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import * as os from "node:os";
import * as path from "node:path";
import {
  DISPATCH_AS_OF_HEADER,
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
  type Interactive,
  isSelfCheck,
  isSummarization,
  messageStream,
  newestMessage,
  ompNatsGuard,
  ompRoot,
  type Request,
  type Rpc,
  resumeId,
  STANDIN_STREAM_ID,
  sendRelayFrame,
  serveStandin,
  spawnInteractive,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { shellQuote } from "@legion/pi-shared/test/test-paths";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled, timeLeft, until as waitUntil } from "@legion/test-fixtures/wait";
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
import { cardLines, readCardLines } from "../test/card-entries";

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

/** The kind line of the wake (src/card-wake.ts, `CardWake`), whatever count it states. */
const WAKE_TEXT = /notice: unread messages/;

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
 * A notice or role message the daemon published, as the listener forwards it to the role holder's
 * agent subject: `agent` its source, as the listener writes for a publish that names none, no
 * sender session, and `urgency` when one is named (a daemon before INFRA-3686 names none).
 */
function daemonEnvelope(summary: string, label: string, urgency?: string): string {
  const minted = createHash("sha256").update(label).digest("hex").slice(0, 32);
  return JSON.stringify({
    event_id: `evt-${label}`,
    source: "agent",
    source_event_id: `source-${label}`,
    topic: "notifications.role.card-delivery",
    dedupe_key: `envoy.role.forward.publish.${minted}`,
    issued_at: Date.now(),
    payload_summary: summary,
    trace_id: `trace-${label}`,
    ...(urgency === undefined ? {} : { urgency }),
  });
}

/** Another session's message to session `sid` through Envoy, its envelope at `urgency`. */
function peerEnvelope(sid: string, summary: string, label: string, urgency: string): string {
  return JSON.stringify({
    event_id: `evt-${label}`,
    source: "agent",
    source_session: "ses_card_delivery_peer",
    source_event_id: `agent.ses_card_delivery_peer.${label}`,
    topic: `notifications.agent.${sid}`,
    dedupe_key: `agent.${sid}.${label}`,
    issued_at: Date.now(),
    payload_summary: summary,
    trace_id: `trace-${label}`,
    urgency,
  });
}

/** The session the Legion daemon writes to Dispatch as, the actor of every event it writes. */
const DAEMON_ACTOR = { kind: "session", id: "legion-daemon:CARD" };

/**
 * A Dispatch event on issue CARD-1 of `type`, by `actor`, carrying `payload`, as Dispatch's outbox
 * publishes it to a session that follows the issue, its envelope at `urgency`: no delivery, so it
 * is a card of the event and no message Dispatch delivers to the session.
 */
function dispatchEventEnvelope(
  type: string,
  actor: { readonly kind: string; readonly id: string },
  payload: Record<string, unknown>,
  summary: string,
  label: string,
  urgency: string
): string {
  return JSON.stringify({
    event_id: `dispatch-${label}`,
    source: "dispatch",
    source_event_id: "1",
    topic: `notifications.dispatch.issue.CARD-1.${type}`,
    dedupe_key: `dispatch-event-${label}`,
    issued_at: Date.now(),
    payload_summary: summary,
    payload: JSON.stringify({
      id: 1,
      issue_key: "CARD-1",
      seq: 1,
      type,
      actor,
      notify: false,
      quiet: false,
      created_at: new Date().toISOString(),
      payload,
    }),
    trace_id: `trace-${label}`,
    urgency,
  });
}

/** A comment the daemon wrote on CARD-1, whose body is `body`: the Dispatch event R5 sends `low`. */
function daemonCommentEnvelope(body: string, label: string, urgency: string): string {
  return dispatchEventEnvelope(
    "comment.created",
    DAEMON_ACTOR,
    {
      id: `comment-${label}`,
      issue_key: "CARD-1",
      author: DAEMON_ACTOR,
      body,
      reply_to: null,
      resolved: false,
      created_at: new Date().toISOString(),
    },
    body,
    label,
    urgency
  );
}

/** A person's answer to an ask on CARD-1 that the daemon opened, whose text is `answer`. */
function askAnsweredEnvelope(answer: string, label: string, urgency: string): string {
  const person = { kind: "user", id: "sami" };
  return dispatchEventEnvelope(
    "ask.answered",
    person,
    {
      id: `ask-${label}`,
      issue_key: "CARD-1",
      author: DAEMON_ACTOR,
      question: "Which way should the change go?",
      options: [{ label: "North" }, { label: "South" }],
      state: "answered",
      answer: { user: person, selected: ["North"], text: answer, at: new Date().toISOString() },
    },
    "Which way should the change go?",
    label,
    urgency
  );
}

/**
 * A person's message delivered to `sid`, directly or on `place.issueKey`, targeted at
 * `place.target` or the session, with the envelope urgency `place.urgency`.
 */
function dispatchMessageEnvelope(
  sid: string,
  messageID: string,
  body: string,
  label: string,
  mode: "aside" | "btw" | "steer",
  place: {
    readonly issueKey?: string;
    readonly target?: string;
    readonly urgency?: string;
  } = {}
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
    ...(place.urgency === undefined ? {} : { urgency: place.urgency }),
  });
}

/** One Messages request the stand-in holds until the test answers it. */
interface Turn {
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
 * other row of this file holds for this checkout's plugin.
 */
const PLUGIN_ENTRY =
  process.env.LEGION_TEST_PI_ENVOY_ENTRY ?? path.join(import.meta.dir, "envoy.ts");

/** The file a session's `/silent` (`silentCommandExtension`) appends its line to each time the host
 *  runs it, in the session's root. */
function silentRanFile(root: string): string {
  return path.join(root, "silent-ran");
}

/** The files of a session's `/held` (`heldCommandExtension`), in the session's root: the line its
 *  handler appends when the host starts it, the line it appends when it ends, and the file whose
 *  presence holds it. */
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

/** A running session with pi-envoy, a real NATS connection to it, and what it sent the stand-in. */
interface CardSession {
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
  /** Relays an envelope and resolves once the session's subscription has taken it. */
  relay(what: string, envelope: string): Promise<void>;
  /** Resolves at `received`, with later relay replies appended as they arrive. */
  relayWatched(what: string, envelope: string): Promise<readonly string[]>;
  /** Publishes a person's Send, `message` or one minted from `label`, in `mode` (a Send, `steer`,
   *  by default), stored by the listener at `storedAt` (now by default), and resolves with its body
   *  once the session asked Dispatch to accept it. The accept answers the body and the mode. */
  send(
    label: string,
    message?: PersonMessage,
    options?: {
      readonly mode?: "aside" | "steer";
      readonly storedAt?: string;
      readonly urgency?: string;
    }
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
  /** The `envoy-message` custom messages the session's store holds, as raw JSON lines: off the
   * session file, read once that file ends on a finished line, so an exact count of them is not
   * one short (`readCardLines`), or off the session's rows under SQL storage (`sqlSessionText`). */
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
  /** Types `text` at an interactive session's terminal and presses Enter once the composer holds
   *  it; an RPC session has no terminal. */
  type(text: string): Promise<void>;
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

/** Where Oh My Pi keeps a session: the session file (its default), or rows of a SQL database
 *  (`OMP_SESSION_STORAGE=sql`, which every Legion workflow session runs:
 *  packages/daemon/internal/podsafety/podsafety.go), where that file is never on disk. */
type SessionStorage = "file" | "sql";

/**
 * The text Oh My Pi's SQL store in the SQLite database `database` holds for the session it keys
 * by `key`, the path the host names as its session file; undefined while it holds none. It is read
 * as the store reads it (`sql-session-storage.ts` `readFull`, at the pinned build): the session
 * row's own content, then its parts in the order of their offsets. One statement reads both, so
 * the read sees one committed write, and a write is whole lines.
 */
function sqlSessionText(database: string, key: string): string | undefined {
  const store = new Database(database, { readonly: true });
  try {
    store.exec("PRAGMA busy_timeout = 5000");
    const rows = store
      .query<{ kind: number; start_offset: number; content: string }, [string]>(
        "SELECT 0 AS kind, 0 AS start_offset, content FROM omp_session_files WHERE path = ?1 " +
          "UNION ALL SELECT 1, start_offset, content FROM omp_session_files_parts WHERE path = ?1"
      )
      .all(key);
    const head = rows.find((row) => row.kind === 0);
    if (head === undefined) return undefined;
    const parts = rows
      .filter((row) => row.kind === 1)
      .sort((first, second) => first.start_offset - second.start_offset);
    return head.content + parts.map((part) => part.content).join("");
  } finally {
    store.close();
  }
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
  options: {
    readonly config?: readonly string[];
    readonly holdStartup?: boolean;
    readonly holdSetup?: boolean;
    readonly extensions?: readonly string[];
    readonly env?: Readonly<Record<string, string>>;
    readonly interactive?: boolean;
    readonly storage?: SessionStorage;
    readonly plugin?: Plugin;
    readonly mainRecords?: boolean;
    readonly silentCommand?: boolean;
    readonly heldCommand?: boolean;
  } = {}
): Promise<CardSession> {
  const {
    config = [],
    holdStartup = false,
    holdSetup = false,
    extensions = [],
    env = {},
    interactive = false,
    storage = "file",
    plugin = "envoy",
    mainRecords = false,
    silentCommand = false,
    heldCommand = false,
  } = options;
  const { binary, nats } = setup();
  const { root, home, workspace, sessions } = await ompRoot(binary, "card-delivery-omp-", cleanup);
  const database = path.join(root, "sessions.db");
  const dsnFile = path.join(root, "sessions.dsn");
  if (storage === "sql") await writeFile(dsnFile, `sqlite://${database}`);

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
    return loaded;
  };

  const frames: object[] = [];
  const responses = new Map<string, HeldAnswer<Record<string, unknown>>>();
  // What ended the process the session runs in now, if anything did: a restart's own stop of the
  // process before it is no failure.
  const closed: { error?: unknown } = {};
  /** The live omp, undefined while a restart has ended one and not yet started the next. */
  let live: Rpc | undefined;
  // Whether the live omp may still be appending to its session file, which decides whether a read
  // of that file withholds a last line with no newline yet (`cardEntries`, `journal`).
  let running = false;
  /** Starts omp over the session's directories with `which` loaded and `args` after the
   *  harness's flags. The end of a life fails the case only while it is the live one: a restart
   *  ends the life before it on purpose. */
  let terminal: Interactive | undefined;
  const start = async (which: Plugin, args: readonly string[]): Promise<void> => {
    const launch = {
      extensions: [...extensions, ...(await extensionsFor(which))],
      home,
      workspace,
      sessions,
      env: {
        ENVOY_URL: base,
        ENVOY_NATS_URL: nats,
        DISPATCH_URL: base,
        DISPATCH_TOKEN,
        ...(holdStartup ? { ENVOY_PASS_DEADLINE_MS: String(Math.floor(timeLeft())) } : {}),
        ...(storage === "sql" && { OMP_SESSION_STORAGE: "sql", OMP_SESSION_SQL_DSN_FILE: dsnFile }),
        ...env,
      },
      args,
    };
    if (interactive) {
      const pane = spawnInteractive(binary, launch, cleanup);
      terminal = pane;
      running = true;
      void pane.exited.then((code) => {
        closed.error = new Error(`omp exited (${code}); its screen:\n${pane.screen()}`);
        running = false;
      });
      return;
    }
    const life = spawnRpc(
      binary,
      {
        ...launch,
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
  if (interactive) {
    await until(
      "the terminal's editor",
      () => (terminal?.screen().includes("Stand-in standin-model") ? true : undefined),
      closed
    );
  }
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
  const relayFrame = async (what: string, envelope: string, storedAt?: string): Promise<void> => {
    streamSeq += 1;
    const within = Math.floor(timeLeft());
    try {
      await sendRelayFrame({
        connection,
        newHeaders: headers,
        sessionID: currentSid(),
        subject: stored(),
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

  const relayWatched = async (what: string, envelope: string): Promise<readonly string[]> => {
    streamSeq += 1;
    const inbox = createInbox();
    const answers = connection.subscribe(inbox);
    cleanup.push(async () => answers.unsubscribe());
    const words: string[] = [];
    void (async () => {
      for await (const word of answers) words.push(codec.decode(word.data));
    })();
    const frame = headers();
    frame.set(RelayHeader.subject, stored());
    frame.set(RelayHeader.streamSeq, String(streamSeq));
    frame.set(RelayHeader.streamID, STANDIN_STREAM_ID);
    frame.set(RelayHeader.delivered, "1");
    frame.set(RelayHeader.storedAt, new Date().toISOString());
    // Published once: the relay subject is subscribed before the session's first registration,
    // which `startSession` and `restart` wait for (envoy.ts's `subscribeRelay`).
    connection.publish(deliverSubject(currentSid()), codec.encode(envelope), {
      headers: frame,
      reply: inbox,
    });
    await until(what, () => (words.length > 0 ? true : undefined), closed);
    if (words[0] !== "received") {
      throw new Error(`${what}: the session answered ${JSON.stringify(words)}, not received`);
    }
    return words;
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
    relay: relayFrame,
    relayWatched,
    async send(label, message = personMessage("SEND", label), sendOptions = {}) {
      const { mode = "steer", storedAt, urgency } = sendOptions;
      sends.set(message.id, { body: message.body, mode });
      await relayFrame(
        `the session to take Send ${label}`,
        dispatchMessageEnvelope(currentSid(), message.id, message.body, label, mode, { urgency }),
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
      frame.set(RelayHeader.streamID, STANDIN_STREAM_ID);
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
      const current = live;
      if (current === undefined) {
        throw new Error(`omp is restarting or interactive: ${String(command.type)} not sent`);
      }
      const id = randomUUID();
      const waiting = Promise.withResolvers<Record<string, unknown>>();
      responses.set(id, waiting);
      current.send({ ...command, id });
      const response = await settled(
        `omp's answer to ${String(command.type)}`,
        Promise.race([waiting.promise, current.closed])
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
      if (storage === "file") return readCardLines(file, writer);
      // The host keys the session's rows by the path it names; none before it stores the session.
      return cardLines(sqlSessionText(database, file) ?? "", writer);
    },
    async journal() {
      // Read in the order `cardEntries` reads, for the same reason.
      const writer = running ? "alive" : "gone";
      const file = (await session.state()).sessionFile;
      if (file === undefined) throw new Error("get_state named no session file");
      return readJournal(file, writer);
    },
    async restart(which = "envoy") {
      if (terminal !== undefined) throw new Error("an interactive session is not restarted");
      const ending = live;
      live = undefined;
      // omp exits once its stdin closes, as a pod's omp ends when its session stops, and the next
      // one resumes the session from its transcript.
      await ending?.end();
      const seen = registrations().length;
      const resume = storage === "sql" ? currentSid() : await resumeId(sessions);
      await start(which, ["--resume", resume]);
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
    async type(typed) {
      const pane = terminal;
      if (pane === undefined) throw new Error("an RPC session has no terminal");
      pane.write(typed);
      // Enter only once the composer holds the text, so the keystrokes reach the editor as typing.
      await until(
        "the typed text in the composer",
        () => (pane.screen().includes(typed) ? true : undefined),
        closed
      );
      pane.write("\r");
    },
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
        command: `touch ${shellQuote(started)}; while [ ! -e ${shellQuote(release)} ]; do sleep 0.1; done; echo released`,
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
// reach pi-envoy inside the host's startup. The pinned build (18.18.6-sami.20261212-072304) reads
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

// A `low` card of the daemon or of a Dispatch event (src/card-wake.ts, `lowCard`) goes into the
// session's stored context with no turn: as `nextTurn` with no `triggerTurn`, which the host
// appends to the context and to the session's store at once, and only to a settled host, since a
// busy one keeps such a card in memory only (src/unwritten-frames.ts, the `stored` hand-over). The
// first turn after that reads it, whatever starts that turn. Its frame is answered `done` once the
// session records the card in its transcript, held or handed, and that record holds the card across
// a stop until the session's store holds it. Every other card is delivered as before. `a low card
// is read at the next turn` and `a low card stored on a branch with no reply` run on SQL storage,
// the storage of every Legion workflow session, since what they check hangs on how the store
// answers a stored card. The cases that need no SQL witness use the file store instead.

/** How long a case watches a session that holds a `low` card for a turn that must not come. */
const QUIET_MS = 30_000;

/** The profile line that keeps a long `bash` call in the foreground: by default the host moves it
 *  to the background when a message is queued, and its result starts a run of its own. */
const FOREGROUND_BASH = ["bash:", "  autoBackground:", "    enabled: false"];

/** A fresh label, and the text of a card that carries it. */
function marked(prefix: string): { readonly label: string; readonly text: string } {
  const id = randomUUID();
  return { label: `${prefix}-${id}`, text: `${prefix.toUpperCase()}-${id.slice(0, 8)}` };
}

/** What of a persisted `low` card's entry the cases read: the host keeps its `details`. */
const StoredEntrySchema = z.object({
  type: z.literal("custom_message"),
  customType: z.literal("envoy-message"),
  details: z.object({ handOver: z.string(), urgency: z.string() }),
});

/**
 * Fails if the session makes a Messages request past the `expected` ones within `ms`, or omp
 * exits. A real clock, deliberately: a host that starts no turn emits nothing to await, and only
 * elapsed time shows the absence.
 */
async function noRequestFor(session: CardSession, ms: number, expected: number): Promise<void> {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    // Throws at once when omp has exited.
    await session.until("omp to be running", () => true);
    const extra = session.turns[expected];
    if (extra !== undefined) {
      throw new Error(`Messages request ${expected} came, on ${newestMessage(extra.request.body)}`);
    }
    await Bun.sleep(200);
  }
  expect(session.turns.length).toBe(expected);
}

/** That `request`'s conversation holds `first`, and holds it before `second`. */
function expectBefore(request: Request, first: string, second: string): void {
  const messages = conversation(request);
  expect(messages).toContain(first);
  expect(messages).toContain(second);
  expect(messages.indexOf(first)).toBeLessThan(messages.indexOf(second));
}

/** Writes an extension of `source` to a scratch file the case removes, and returns its path. */
async function fixtureExtension(name: string, source: string): Promise<string> {
  const directory = await mkdtemp(path.join(os.tmpdir(), "card-delivery-fixture-"));
  cleanup.push(() => rm(directory, { recursive: true, force: true }));
  const file = path.join(directory, name);
  await writeFile(file, source);
  return file;
}

/** Waits until the session's store holds the card that carries `card`, and returns that line. The
 *  host stores no session before the session's first assistant message, so a store that does not
 *  hold the session yet holds no card. */
async function storedLine(session: CardSession, card: string): Promise<string> {
  return session.until(`the card ${card} in the session's store`, async () => {
    const entries = await session.cardEntries().catch((error: unknown) => {
      if (error instanceof Error && "code" in error && error.code === "ENOENT") return [];
      throw error;
    });
    return entries.find((entry) => entry.includes(card));
  });
}

/** Waits until the session answers `done` to the frame of `card`, whose words are `words`: the
 *  session recorded the card, so the stream's copy and the resume point below it go. */
async function answeredDone(
  session: CardSession,
  card: string,
  words: readonly string[]
): Promise<void> {
  await session
    .until(`the done of the card ${card}`, () => (words.includes("done") ? true : undefined))
    .catch((error: unknown) => {
      throw new Error(`${String(error)}; the session answered ${JSON.stringify(words)}`);
    });
}

test.skipIf(skip)("a low card is read at the next turn", async () => {
  const session = await startSession({ storage: "sql" });
  await session.settled();

  // A daemon notice, sent low, to an idle session: no turn, and the task's turn reads it.
  const notice = marked("low-notice");
  const noticeWords = await session.relayWatched(
    "the session to take the low notice",
    daemonEnvelope(notice.text, notice.label, "low")
  );
  await noRequestFor(session, QUIET_MS, 0);
  // The session has had no reply, so its store holds nothing yet, but the session recorded the
  // card: the frame is done, and holds no place in the relay until the store holds the card.
  await answeredDone(session, notice.text, noticeWords);
  const task = `TASK-${randomUUID().slice(0, 8)}`;
  await session.command({ type: "prompt", message: task });
  const first = await session.nextTurn("the task's first model request");
  expect(newestMessage(first.request.body)).toContain(task);
  expectBefore(first.request, notice.text, task);
  first.reply([text("Did the task.")]);
  await session.settled();
  // The task's reply put the session in its store, and the notice with it.
  await storedLine(session, notice.text);

  // A Dispatch event the daemon wrote, sent low: no turn, and a med card's turn reads it.
  const comment = marked("low-comment");
  const commentWords = await session.relayWatched(
    "the session to take the low Dispatch event",
    daemonCommentEnvelope(comment.text, comment.label, "low")
  );
  await noRequestFor(session, 10_000, 1);
  // The store holds the session now: the stored card is done, and waits for no later card.
  await answeredDone(session, comment.text, commentWords);
  const card = marked("med-card");
  await session.relay("the session to take the med card", daemonEnvelope(card.text, card.label));
  const second = await session.nextTurn("the turn the med card started");
  expectBefore(second.request, comment.text, card.text);
  // The stored card reaches the model once: the med card's turn did not hand it again.
  expect(conversation(second.request).split(comment.text).length - 1).toBe(1);
  second.reply([text("Read the cards.")]);
  await probe(session, second.index + 1);

  for (const low of [notice.text, comment.text]) {
    const { details } = StoredEntrySchema.parse(JSON.parse(await storedLine(session, low)));
    expect(details).toEqual({ handOver: "inert", urgency: "low" });
  }
});

// A session's run takes a card handed while it streams at its next step, so a `low` card that
// comes then is held until the session is idle and stored then, and the turn after reads it.
test.skipIf(skip)("a low card that comes during a turn is read at the turn after it", async () => {
  // A tool call of 20 seconds, during which a low card and then a med card come.
  const session = await startSession({ config: FOREGROUND_BASH });
  await session.command({ type: "prompt", message: "Start the long tool call." });
  const first = await session.nextTurn("the first model request");
  const started = path.join(session.root, "tool-started");
  first.reply([call("bash", { command: `touch '${started}'; sleep 20; echo slept` })]);
  await session.until("the 20 s tool call to start", async () =>
    (await Bun.file(started).exists()) ? true : undefined
  );
  const low = marked("low-during");
  const lowWords = await session.relayWatched(
    "the session to take the low card",
    daemonEnvelope(low.text, low.label, "low")
  );
  // Held while the tool call runs, and recorded: its frame is done during the turn, so a later
  // card waits on no place in the relay.
  await answeredDone(session, low.text, lowWords);
  const med = marked("med-during");
  await session.relay(
    "the session to take the med card",
    daemonEnvelope(med.text, med.label, "med")
  );
  const next = await session.nextTurn("the run's model request after the tool call");
  expect(conversation(next.request)).toContain(med.text);
  expect(conversation(next.request)).not.toContain(low.text);
  next.reply([text("Read the med card.")]);
  // The run made no model call for the low card after its last one: the card is stored.
  await storedLine(session, low.text);
  await session.settled();
  await answeredDone(session, low.text, lowWords);
  await noRequestFor(session, 5_000, next.index + 1);
  const waking = marked("med-after");
  await session.relay(
    "the session to take the med card after the run",
    daemonEnvelope(waking.text, waking.label, "med")
  );
  const after = await session.nextTurn("the turn the med card started");
  expectBefore(after.request, low.text, waking.text);
  after.reply([text("Read both cards.")]);
  await session.settled();

  // A turn that ends with a continuation, which starts the next turn at once, as the phase
  // reminder's does: the low card that came during the turn waits through it, and is stored
  // once the session is idle.
  const reminder = `CONTINUE-${randomUUID().slice(0, 8)}`;
  const continuation = await fixtureExtension(
    "stop-continuation.ts",
    `export default function stopContinuation(pi) {
  let continued = false;
  pi.on("session_stop", async (event) => {
    if (continued || event.signal?.aborted) return undefined;
    continued = true;
    return { continue: true, additionalContext: process.env.CARD_DELIVERY_CONTINUATION };
  });
}
`
  );
  const continued = await startSession({
    extensions: [continuation],
    env: { CARD_DELIVERY_CONTINUATION: reminder },
  });
  await continued.command({ type: "prompt", message: "Start the continued turn." });
  const held = await continued.nextTurn("the first model request");
  const lowBeforeEnd = marked("low-continued");
  const lowBeforeEndWords = await continued.relayWatched(
    "the session to take the low card",
    daemonEnvelope(lowBeforeEnd.text, lowBeforeEnd.label, "low")
  );
  held.reply([text("Done for now.")]);
  const resumed = await continued.nextTurn("the continuation's model request");
  expect(conversation(resumed.request)).toContain(reminder);
  expect(conversation(resumed.request)).not.toContain(lowBeforeEnd.text);
  resumed.reply([text("Still done.")]);
  await storedLine(continued, lowBeforeEnd.text);
  await continued.settled();
  await answeredDone(continued, lowBeforeEnd.text, lowBeforeEndWords);
  const wakingAgain = marked("med-continued");
  await continued.relay(
    "the session to take the med card",
    daemonEnvelope(wakingAgain.text, wakingAgain.label, "med")
  );
  const later = await continued.nextTurn("the turn the med card started");
  expect(later.index).toBe(resumed.index + 1);
  expectBefore(later.request, lowBeforeEnd.text, wakingAgain.text);
  later.reply([text("Read both cards.")]);
  await continued.settled();
});

test.skipIf(skip)("a low card survives a stop of the session", async () => {
  const session = await startSession({ config: FOREGROUND_BASH });
  await session.command({ type: "prompt", message: "Start the turn before the stop." });
  const held = await session.nextTurn("the first model request");
  const low = marked("low-stop");
  const lowWords = await session.relayWatched(
    "the session to take the low card",
    daemonEnvelope(low.text, low.label, "low")
  );
  held.reply([text("Done before the stop.")]);
  // Once the turn is over the card is in the session's store, which is what a stop keeps: a
  // card handed while the turn ran would stay in Oh My Pi's memory and go with the process.
  await storedLine(session, low.text);
  await session.settled();
  // Answered done before the stop: the listener sends the frame to no later process.
  await answeredDone(session, low.text, lowWords);

  await session.restart();
  const card = marked("med-restart");
  await session.relay(
    "the restarted session to take the med card",
    daemonEnvelope(card.text, card.label, "med")
  );
  const turn = await session.nextTurn("the first model request after the restart");
  expectBefore(turn.request, low.text, card.text);
  turn.reply([text("Read both cards.")]);
  await session.settled();

  // A low card held when the session stops: the tool call keeps the turn going, so the card is
  // held, not stored, when the process ends. Its frame was answered done once the session
  // recorded the card, so the listener sends it to no later process: the record keeps it, and
  // the restarted session stores it, where the next turn reads it.
  await session.command({ type: "prompt", message: "Start the long tool call." });
  const busy = await session.nextTurn("the long tool call's model request");
  const started = path.join(session.root, "stop-tool-started");
  busy.reply([call("bash", { command: `touch '${started}'; sleep 20; echo slept` })]);
  await session.until("the 20 s tool call to start", async () =>
    (await Bun.file(started).exists()) ? true : undefined
  );
  const heldLow = marked("low-held-stop");
  const heldWords = await session.relayWatched(
    "the session to take the low card during the tool call",
    daemonEnvelope(heldLow.text, heldLow.label, "low")
  );
  await answeredDone(session, heldLow.text, heldWords);
  await session.restart();
  const waking = marked("med-held-restart");
  await session.relay(
    "the restarted session to take the med card",
    daemonEnvelope(waking.text, waking.label, "med")
  );
  const after = await session.nextTurn("the first model request after the stop in the tool call");
  expectBefore(after.request, heldLow.text, waking.text);
  after.reply([text("Read both cards.")]);
  await session.settled();
});

test.skipIf(skip)("a low card at startup is owed no wake", async () => {
  // No start-turn mark: the card comes while Oh My Pi starts, held inside its startup.
  const session = await startSession({ holdStartup: true });
  const low = marked("low-startup");
  const lowWords = await session.relayWatched(
    "the starting session to take the low card",
    daemonEnvelope(low.text, low.label, "low")
  );
  session.releaseStartup();
  await session.state();
  await noRequestFor(session, QUIET_MS, 0);
  // The session has had no reply, so its store holds nothing yet, but the session recorded the
  // card: the frame is done.
  await answeredDone(session, low.text, lowWords);
  const card = marked("med-startup");
  await session.relay(
    "the session to take the med card",
    daemonEnvelope(card.text, card.label, "med")
  );
  const turn = await session.nextTurn("the turn the med card started");
  expectBefore(turn.request, low.text, card.text);
  turn.reply([text("Read both cards.")]);
  await session.settled();
  await storedLine(session, low.text);

  // A start-turn mark, as the Legion entry keeps it for its controller's start: unsent from
  // `session_start`, sent with the start prompt (its `input`), cleared at its `agent_start`.
  const startupTurn = path.resolve(import.meta.dir, "../../pi-shared/src/startup-turn.ts");
  const mark = await fixtureExtension(
    "start-turn-mark.ts",
    `import { clearStartupTurn, markStartupTurnPending, markStartupTurnSent } from ${JSON.stringify(startupTurn)};
export default function startTurnMark(pi) {
  let session = "";
  let sent = false;
  pi.on("session_start", async (_event, context) => {
    session = context.sessionManager.getSessionId();
    markStartupTurnPending(session);
  });
  pi.on("input", async () => {
    if (!sent) {
      sent = true;
      markStartupTurnSent(session);
    }
    return undefined;
  });
  pi.on("agent_start", async () => {
    clearStartupTurn(session);
  });
}
`
  );
  const withMark = await startSession({ holdStartup: true, extensions: [mark] });
  const lowMarked = marked("low-marked");
  const lowMarkedWords = await withMark.relayWatched(
    "the starting session to take the low card",
    daemonEnvelope(lowMarked.text, lowMarked.label, "low")
  );
  withMark.releaseStartup();
  await withMark.state();
  const start = `START-${randomUUID().slice(0, 8)}`;
  await withMark.command({ type: "prompt", message: start });
  const startTurn = await withMark.nextTurn("the start turn's model request");
  expect(newestMessage(startTurn.request.body)).toContain(start);
  startTurn.reply([text("Started.")]);
  await withMark.settled();
  await noRequestFor(withMark, QUIET_MS, startTurn.index + 1);
  await answeredDone(withMark, lowMarked.text, lowMarkedWords);
  const markedCard = marked("med-marked");
  await withMark.relay(
    "the session to take the med card",
    daemonEnvelope(markedCard.text, markedCard.label, "med")
  );
  const later = await withMark.nextTurn("the turn the med card started");
  expectBefore(later.request, lowMarked.text, markedCard.text);
  later.reply([text("Read both cards.")]);
  await withMark.settled();
});

test.skipIf(skip)("a low card spares an interactive session", async () => {
  const session = await startSession({ interactive: true });
  const low = marked("low-terminal");
  const lowWords = await session.relayWatched(
    "the terminal to take the low card",
    daemonEnvelope(low.text, low.label, "low")
  );
  await noRequestFor(session, QUIET_MS, 0);
  // The session has had no reply, so its store holds nothing yet, but the session recorded the
  // card: the frame is done.
  await answeredDone(session, low.text, lowWords);
  const typed = `TYPED-${randomUUID().slice(0, 8)}`;
  await session.type(typed);
  const turn = await session.nextTurn("the typed message's model request");
  expect(newestMessage(turn.request.body)).toContain(typed);
  expectBefore(turn.request, low.text, typed);
  turn.reply([text("Read the card and the message.")]);
});

// The cards that stay as they were: a daemon card of any other urgency or none, a card from
// another session, a message Dispatch delivers to the session, and an ask's card from Dispatch,
// each of them at `low` where it can say so. Each starts its own turn.
test.skipIf(skip)("every other card starts a turn as today", async () => {
  const session = await startSession();
  await session.settled();
  const kinds: readonly (readonly [
    string,
    (card: { label: string; text: string }) => Promise<string>,
  ])[] = [
    ...(["med", "high", "blocking"] as const).map(
      (urgency) =>
        [
          `a daemon card at ${urgency}`,
          async (card: { label: string; text: string }) => {
            await session.relay(urgency, daemonEnvelope(card.text, card.label, urgency));
            return card.text;
          },
        ] as const
    ),
    [
      "a daemon card with no urgency",
      async (card) => {
        await session.relay("no urgency", daemonEnvelope(card.text, card.label));
        return card.text;
      },
    ],
    [
      "another session's card at low",
      async (card) => {
        await session.relay("a peer", peerEnvelope(session.sid, card.text, card.label, "low"));
        return card.text;
      },
    ],
    [
      "a message Dispatch delivers at low",
      (card) => session.send(card.label, undefined, { urgency: "low" }),
    ],
    [
      "an ask's card from Dispatch at low",
      async (card) => {
        await session.relay("an answer", askAnsweredEnvelope(card.text, card.label, "low"));
        return card.text;
      },
    ],
  ];
  for (const [index, [name, deliver]] of kinds.entries()) {
    const shown = await deliver(marked(`other-${index}`));
    const turn = await session.nextTurn(`the turn ${name} started`);
    expect(turn.index).toBe(index);
    expect(conversation(turn.request)).toContain(shown);
    turn.reply([text(`Read ${name}.`)]);
    await session.settled();
  }
  await probe(session, kinds.length);
});

/** The entries Oh My Pi's SQL store holds for the session `file` names, each line parsed. */
function storeEntries(database: string, file: string): Record<string, unknown>[] {
  return (sqlSessionText(database, file) ?? "")
    .split("\n")
    .filter((line) => line.trim() !== "")
    .map((line) => JSON.parse(line) as Record<string, unknown>);
}

/** The role of a message entry, or undefined for any other entry. */
function entryRole(entry: Record<string, unknown>): unknown {
  const { message } = entry;
  return entry.type === "message" && typeof message === "object" && message !== null
    ? (message as Record<string, unknown>).role
    : undefined;
}

// Oh My Pi stores every entry of a session once any entry of it is an assistant message, on any
// branch of its tree, and appends a stored card at the leaf it has then. A person's edit of the
// first prompt moves the leaf to before it, a branch with no reply, where a low card is stored, and
// a move back to the reply leaves that card on a branch the session is no longer on. The store
// holds it all the same, and the stored-card check reads every branch (`storedEntries`,
// `storeHoldsSession`), so the ledger records the frame shown. A check that read only the branch
// the session is on never found the card, and its frame held a place of the session consumer's
// ack-pending and its resume point for the life of the process (dispatch://INFRA-3686/spec R5).
// The frame is answered `done` once the session records the card; the ledger's record of it is the
// store's witness.
test.skipIf(skip)(
  "a low card stored on a branch with no reply, then left for one with a reply, is answered done",
  async () => {
    const session = await startSession({ storage: "sql" });
    await session.command({ type: "prompt", message: "First task." });
    const first = await session.nextTurn("the first model request");
    first.reply([text("Done.")]);
    await session.settled();
    const file = (await session.state()).sessionFile;
    if (file === undefined) throw new Error("get_state named no session file");
    const database = path.join(session.root, "sessions.db");
    const entries = await session.until("the first reply in the store", () => {
      const held = storeEntries(database, file);
      return held.some((entry) => entryRole(entry) === "assistant") ? held : undefined;
    });
    const prompt = entries.find((entry) => entryRole(entry) === "user");
    const reply = entries.find((entry) => entryRole(entry) === "assistant");
    if (typeof prompt?.id !== "string" || typeof reply?.id !== "string") {
      throw new Error("the store holds no prompt and reply with ids");
    }
    // The person edits the first prompt: the leaf moves to before it.
    await session.command({ type: "navigate_tree", entryId: prompt.id });
    const low = marked("low-tree");
    const words = await session.relayWatched(
      "the session to take the low card",
      daemonEnvelope(low.text, low.label, "low")
    );
    await session.until("the low card in the store", () =>
      storeEntries(database, file).some(
        (entry) => entry.type === "custom_message" && JSON.stringify(entry).includes(low.text)
      )
        ? true
        : undefined
    );
    await noRequestFor(session, 12_000, 1);
    // The person goes back to the first reply without sending the edit.
    await session.command({ type: "navigate_tree", entryId: reply.id });
    await noRequestFor(session, 12_000, 1);
    expect(words).toContain("done");
    await session.until("the ledger's record of the low card in the store", () =>
      storeEntries(database, file).some(
        (entry) =>
          entry.type === "custom" &&
          entry.customType === "envoy-replay-delivered" &&
          JSON.stringify(entry.data).includes(`evt-${low.label}`)
      )
        ? true
        : undefined
    );
  }
);

// What people wrote to the session (src/session-answers-context.ts) is a list every model request
// carries, and a person's Dispatch message to the session that its own delivery reached (a Send,
// an Aside, a BTW, a command Send, a message on an issue targeted at it or at a role it holds: an
// item the answers route marks `targeted`) is in it only once the session has taken that message:
// into its conversation, or, for a BTW, once its side turn's answer is posted, and for a command
// Send once the command ended, which its item's outcome shows where it reads `ran`, `refused` or
// `not_sent`, and the session's own take record shows where it reads `not_known`. A list that held
// such a message sooner would tell the model of a message the host still holds, or show it beside
// the turn that brings it. Nothing else of the list changes: each case's list is main's list of the
// same response, block for block, with only those messages' blocks left out (`expectedListBlock`).
// The stand-in Dispatch serves each response as the route gives it and filters nothing; the cases
// read only what the host sends the model, each list being a user message whose first text starts
// with SESSION_ANSWERS_MARKER, and what the host wrote to the session file.

/** The response a request's list was read from: the answers response the stand-in served last
 *  before the request reached it. */
function servedFor(turn: Turn): Served {
  if (turn.served === undefined) {
    throw new Error(`request ${turn.index + 1} reached the stand-in before any answers response`);
  }
  return turn.served;
}

/** The messages a request leaves out of every list it carries: each of `untaken`, which the
 *  session has not taken, and each targeted message of the response it read that it carries as
 *  its new input. */
function gatedAt(turn: Turn, untaken: Iterable<string> = []): Set<string> {
  return new Set([...untaken, ...newInputIds(turn.request, servedFor(turn).response)]);
}

/**
 * The lists each request of a case carried, against the lists it must carry (`ListHistory`): each
 * request is read in turn as the case drives it, and checked once the case has driven every stage
 * (`settle`), so a run that fails at an early stage still drives the later ones, and its failure
 * names every stage whose lists differ, with the request, the response it read and the messages it
 * gated.
 */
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

  /** Reads the lists `turn` carries, decided with the messages `gated` names left out, and
   *  answers them. */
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

/**
 * The items of a list the take rule holds back none of, each a kind the list must keep as main
 * keeps it: a person's message on ISSUE that reached the session through the issue, so it has no
 * `targeted` field; a comment; an answer to the session's ask; a reply in a comment thread; and a
 * command Send whose final outcome Dispatch recorded (`ran`), which counts as taken from its item
 * alone. Newest first, from 5 to 40 minutes before `now`.
 */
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

/** `response` without the items `ids` names: the same rows before those messages existed. */
function withoutItems(response: RouteResponse, ids: readonly string[]): RouteResponse {
  return {
    ...response,
    items: response.items.filter((item) => !ids.includes(item.id)),
    total: response.total - ids.length,
  };
}

/**
 * The items a case's lists hold beside the messages it drives (`driven`), newest first, and the
 * targeted messages among them that wait for a take the case never gives, which every list leaves
 * out. With a recording of the head route (`recordedAnswers`), its items as the route answers this
 * session, but the ones the case drives, beside a comment on an issue and an answer to the
 * session's ask, kinds the recording holds none of. Without one, `preservedItems`, of which none
 * waits.
 */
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

/** The item of a message a case drives: with a recording, the recorded item of the case named
 *  `name`, as the route answers this session, so the case relays a frame for that very row; without
 *  one, the item `built` makes. */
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

/** Waits until the host's steering queue holds every one of `texts`, in that order. */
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

// A Send in the host's queue, against main's list of the same rows. Oh My Pi's default steering
// mode is one at a time: the host takes one queued message per step. So an RPC steer queued ahead
// of a person's Send holds the Send back one step: the step after the held request takes the
// steer, the next one the Send, and only the one after that follows the session's reply to it. A
// person's Aside sent beside them is typed input too (`sendUserInput` with `deliverAs: "aside"`,
// tagged with its id), which the host takes at a step boundary with every other aside: at the
// steer's step or the Send's. Dispatch lists both from their delivery on, so each request reads
// them; the request that carries each as its new input leaves it out as well. The list also holds
// every kind of item it must keep, and is long enough that the route cut it at its character cap,
// at an item at the edge of the 72-hour window (`cappedTail`): a list that took the Send or the
// Aside out and rendered the rest again would show that item, which main's list of the same
// response leaves out.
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
    // A tool the host runs to its end: a `bash` call is moved to the background when a message
    // is queued, and its result starts a run of its own.
    first.reply([call("read", { path: "." })]);

    const second = await session.nextTurn("the request that takes the steer");
    expect(newInput(second.request)).toContain(steer);
    expect(carriesAsNewInput(second.request, send.body)).toBe(false);
    expect(
      (await session.state()).queuedMessages.steering.some((chip) => chip.includes(send.body)),
      "the Send still waits in the steering queue"
    ).toBe(true);
    // The Aside waits for a step boundary or is this request's new input: untaken either way.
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
    // An Aside the steer's step took is in the conversation now, and so in this request's list.
    lists.record(
      third,
      gatedAt(third, rest.untaken),
      "the request that carries the Send as its new input"
    );
    third.reply([call("read", { path: "." })]);

    const fourth = await session.nextTurn("the request after the session's reply to the Send");
    expect(carriesAsNewInput(fourth.request, send.body)).toBe(false);
    const newest = lists
      .record(fourth, gatedAt(fourth, rest.untaken), "the request after both takes")
      .at(-1);
    fourth.reply([text("Read the Send and the Aside.")]);
    await session.settled();
    // Every stage's list against main's first, the requests before each take among them, so a
    // list that is wrong while the Send waits fails there before any check of a later one.
    lists.settle();
    expect(newest, "the newest list after both takes").toContain(`Direct message ${send.id}`);
    expect(newest, "the newest list after both takes").toContain(aside.body);

    // The host's own record: each take is the typed turn it wrote with the message's tag, and no
    // list the session recorded sending (`envoy-answers-sent`) before that turn names the message,
    // as the production check reads a native journal.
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

// Messages whose frames have not reached a resumed session, against main's list of the same rows.
// Dispatch lists a person's message from the moment the listener stored it for the session, which
// is before the session holds its frame: a session that is not running has its frames stored and
// relayed once it runs again (the route lists the `queued` delivery). Here the session stops,
// Dispatch lists a Send and a message on an issue, both targeted at it, and the session is resumed
// under the same id while the stand-in listener holds both frames, so the resumed process's first
// request reads the list before either frame has reached it. Then both frames come, as stored while
// it was stopped: the Send, the user's own turn, which starts a turn of its own, and, while that
// turn's request is held, the message on the issue, a card the host takes at a step of that run.
// Each take is read off the file the host wrote, and a request after both takes holds both.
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

    // The session stops; the listener stores both messages for it, and Dispatch lists both.
    const storedAt = new Date().toISOString();
    session.answers(stored);
    await session.restart();
    expect(session.sid, "the session id the resumed process registered").toBe(sid);

    await session.command({ type: "prompt", message: "Resumed case h." });
    const resumed = await session.nextTurn("the resumed process's first model request");
    // The same conversation, taken up again: the first process's turn is in it.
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
    // The card waits as an aside for a step boundary of the run, so each request until one takes
    // it is answered with another `read` call, and the run goes on to its next step.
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
    const newest = lists
      .record(after, gatedAt(after, rest.untaken), "the request after both takes")
      .at(-1);
    after.reply([text("Read the Send and the message on the issue.")]);
    await session.settled();
    lists.settle();
    expect(newest, "the newest list after both takes").toContain(`Direct message ${send.id}`);
    expect(newest, "the newest list after both takes").toContain(`/message/${onIssue.id}`);

    // The takes as the host wrote them, in the file of the resumed session, which is named by the
    // session's id: the Send's typed turn, tagged with its id, and the card whose details name the
    // message on the issue.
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

// The rollout, against main's list of the same rows. A session the plugin of the release before
// this one ran: its file holds what that plugin leaves, written here through the host's own API as
// that plugin writes it (`mainRecordsExtension`), with this plugin loaded in no life before the
// resume. A Send it handled and never took: its handled attempt (`HANDLED_ATTEMPT_ENTRY`, written
// before Dispatch is asked to accept it) and no message, as when the process stopped while the Send
// waited in the queue. A Send it took as a typed turn, tagged with its id, and a message on an
// issue it took as a card whose details name it. Command Sends whose items read `ran`, `refused`
// and `not_sent`, which show the command ended, and one that reads `not_known`, from which nothing
// is inferred, each with its handled attempt. The session is resumed under this plugin with the
// handled Send's redelivered frame held. Its first list leaves out the handled Send and the
// `not_known` command, and holds every other message as main's list holds it. Then the same rows
// read at a cut (`Dispatch-As-Of`), whose 72 hours count back from the cut and so hold an item the
// present's window no longer does: the same messages are left out, and nothing else changes.
test.skipIf(skip)(
  "a session the release before left keeps a handled-but-untaken Send and a command with no known outcome out of its first list, and its taken messages and ended commands in it",
  async () => {
    const session = await startSession({ plugin: "none", mainRecords: true });
    const recorded = await recordedAnswers();
    /** The message of the role the recording names `name`, or `built` without a recording. */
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
    // The rows: with a recording, its own; without one, two hours old and older.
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
    // The cut the last stage reads at: after the newest row, so its window holds every row, and
    // before now, so an item can sit inside its window and outside the present's.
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

    // An item the cut's window holds and the present's window no longer does, as far inside the
    // one as it is outside the other.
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

// A Dispatch released before the `targeted` field, against main's list of the same rows: it
// serves its message items without it, and the plugin applies the rule to no item without it, so
// the list a request carries is the one served, as main carries it: a Send whose frame never
// reached the session and a command with no known outcome among it. With a recording, the
// route's response at main for the recorded rows where it was recorded, else the head route's
// recorded response without the field.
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

// The plain-text take path, against main's list of the same rows. On an Oh My Pi without typed
// input, the plugin takes an accepted Send through `pi.sendUserMessage`, whose user message
// carries no tag, so no record the host writes names the message: the plugin writes a take record
// of its own once the host has written that message. The host here is the real Oh My Pi, its
// extension API handed to the plugin without `sendUserInput` (`untypedHostExtension`), as such a
// host's API has none.
test.skipIf(skip)(
  "a Send a host without typed input takes as plain text is in no list until its turn, and in the lists after it",
  async () => {
    const session = await startSession({ plugin: "untyped" });
    const sid = session.sid;
    // The plugin read the host as one without typed input: its registration offers no shell
    // input, which it offers wherever the host has `sendUserInput`.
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

// The command take paths, against main's list of the same rows. A command Send enters no
// conversation: the plugin runs a `!` line in its own shell and hands a `/` line to the host's
// typed input, and posts what it printed as its reply. While the command runs, Dispatch has
// recorded no outcome and its item reads `not_known`, which shows nothing ended, so every list
// leaves it out. Once its final reply is posted with an outcome, Dispatch records it, and the item
// reading `ran` or `refused` is taken from the item alone. A command that ended with no outcome
// posted still reads `not_known`, and only the plugin's take record, written once its final reply
// is posted, brings it in: here `/effort` with a level, which the stand-in model, having no
// thinking levels, answers with a line the plugin reports with no outcome (`typedInputAnswer`).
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
    // A recording's rows can be newer than the command, so every response is put in the route's
    // order (`newestFirst`).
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
    // The `!` report the plugin queued for the agent's next turn is this request's new input.
    lists.record(
      afterCommands,
      gatedAt(afterCommands, rest.untaken),
      "the request after the commands' final replies"
    );
    afterCommands.reply([text("Read the commands.")]);
    await session.settled();
    await session.command({ type: "prompt", message: "Later." });
    const later = await session.nextTurn("a later request");
    const newest =
      lists.record(later, gatedAt(later, rest.untaken), "a later request").at(-1) ?? "";
    later.reply([text("Read them.")]);
    await session.settled();
    lists.settle();
    for (const { id } of [shell, refused, ended]) {
      expect(newest, "the newest list after the commands ended").toContain(`Command history ${id}`);
    }

    const journal = await session.journal();
    expect(
      entriesWhere(journal, takeRecordNaming(ended.id)).length,
      `the take record of the command that ended with no outcome: ${journalEvidence(journal, [ended.id])}`
    ).toBeGreaterThan(0);
  }
);

// The BTW take path, against main's list of the same rows. A BTW is answered in a side turn that
// adds nothing to the conversation, and its answer is posted on Dispatch: its take record is
// written once that answer is posted. A request of the run made while the side turn is still held
// leaves it out.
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

// A `/` command that prints nothing, against main's list of the same rows: the host runs it and
// answers that it handled a command with no output, so the plugin posts no reply, and the item
// reads `not_known`, as a command not answered yet does. The host's answer is the command's end,
// and the plugin's take record of it, written then, brings it into the lists after it. The
// command is the stand-in host extension's `/silent` (`silentCommandExtension`), whose handler
// writes a line of its own when it runs, the proof that the host ran it, apart from the take.
// With a recording, the recorded case of a command accepted with no reply, whose words are that
// command.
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
    // The plugin reads the host's answer in the run that answers the input, before the host takes
    // the next RPC command, so a settled session has the command's take behind it.
    await session.settled();
    // The prompt's words hold no command line, so the request's new input names no message.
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

// A `/` command the host runs during a running turn, against main's list of the same rows. Oh My
// Pi runs an extension's command as soon as the plugin hands it over, while the turn goes on, and
// answers the typed input only once the command's handler returns (`#dispatchPrompt` in the
// pinned build's agent-session.ts). So the running turn makes model requests between the hand-off
// and the command's end: those read its item `not_known`, as a command still running reads, and
// leave it out. Once the host has ended it, its take record brings it into the lists after it,
// with its mark as main prints it. The command is the stand-in extension's `/held`
// (`heldCommandExtension`), which runs until the case removes its hold file.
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

    // The turn is running: its first request is held. The plugin hands the command to the host,
    // which starts it at once.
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
    // The host is not idle while the command runs, so the case reads the session file now.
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

/** The role the session holds that a person's Send to a role names (`role:<name>`): the one the
 *  route's database-backed check makes the session the holder of. */
const HELD_ROLE = "reviewer";

// A person's Send to a role the session holds, on an issue, against main's list of the same rows.
// Dispatch lists it from its delivery to the session on, and the session takes it only as a card:
// a message on an issue is no turn of the user's own, so the plugin asks Dispatch to accept
// nothing for it, and the card whose details name it is its take. A request while its frame is
// held leaves it out, and so does the request that carries the card as its new input; a request
// after the card holds it. With a recording, the recorded Send to the session's role on the issue.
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

    // Dispatch has delivered the Send to the role's holder; its frame is still held.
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

    // The take as the host wrote it: the card whose details name the Send, and no turn of the
    // user's own, for which Dispatch was never asked to accept it.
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

/** The responses the row below serves: the head route's, which marks each message the session's
 *  own delivery reached, and main's for the same rows. With a recording (`recordedAnswers`), its
 *  head response and its main response, or the head's without the field where main's was not
 *  recorded, each as the route answers this session; without one, rows built here. */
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

// A plugin released before the field, through a real host, and the field against main's list:
// one session reads the head route's response, the other the same rows without the field
// (`targetedPair`). Run with LEGION_TEST_PI_ENVOY_ENTRY naming the entry of a plugin released
// before the field (its `dist/envoy.js`), and the recording the route's database-backed check
// made (`recordedAnswers`), it shows that the released plugin reads the head route's response,
// field and all, as it reads main's. With this checkout's plugin, the list of the response with the
// field leaves out its targeted messages that wait for a take, which a fresh session has given
// none, and nothing else, and the list of the response without it is main's.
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
