import { createHash, randomUUID } from "node:crypto";
import {
  AGENT_STREAM_PROTOCOL,
  type AgentStreamInterruptAnswer,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  isAgentStreamTurnFrame,
  parseAgentStreamInterruptAnswer,
} from "@legion/contracts";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer";
import type { PiApi } from "@legion/pi-shared/pi-types";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import type { EnvoyModule } from "./envoy-module";
import { createPi, rowSessionShutdown, sessionContext, settle } from "./extension-harness";
import { natsState, response, rowCheck, standInFetch, stillOn } from "./listener-stand-in";
import type { SessionContext } from "./stand-in-host";

export const RECORDED_SESSION = "ses_recorded";
export const RECORDED_AGENT = `notifications.agent.${RECORDED_SESSION}`;
export const RECORDED_STREAM = "stream-recorded";
export const RECORDED_MESSAGE = "44444444-4444-4444-8444-444444444444";

export interface JournalRow {
  readonly id: string;
  readonly parentId: string | null;
  readonly timestamp: string;
  readonly type: string;
  readonly [field: string]: unknown;
}

interface JournalBinding {
  readonly sessionId: string;
  readonly journalId: string;
}

interface EntryReference {
  readonly binding: JournalBinding;
  readonly entryId: string;
}

interface HostMessage {
  readonly customType: string;
  readonly content: string;
  readonly display: boolean;
  readonly details?: Readonly<Record<string, unknown>>;
}

/**
 * One journal of the pinned Oh My Pi fork: the rows its session holds, and which of them its store
 * holds. Bindings and references are the journal's own objects, as the fork's are, so a caller can
 * confirm only a row this journal named to it.
 */
export class ConfirmedJournal {
  readonly rows: JournalRow[];
  readonly #stored = new Set<string>();
  readonly #offBranch = new Set<string>();
  readonly #released = new Set<string>();
  readonly #waiting = new Map<string, JournalRow>();
  readonly #bindings = new WeakSet<object>();
  readonly #references = new WeakMap<object, string>();
  readonly #withheld = new Map<string, () => void>();
  #holds: ((row: JournalRow) => boolean) | undefined;
  #failure: Error | undefined;
  #written = true;
  #changed = Promise.withResolvers<void>();

  constructor(
    rows: readonly JournalRow[] = [],
    readonly sessionId = RECORDED_SESSION,
    readonly journalId = `journal-${sessionId}`
  ) {
    this.rows = [...rows];
    for (const row of rows) this.#stored.add(row.id);
  }

  /** Adds a row to the session. A journal its host left or that a kill ended takes none. */
  append(type: string, fields: Readonly<Record<string, unknown>>): JournalRow {
    const row: JournalRow = {
      ...fields,
      id: randomUUID(),
      parentId: this.rows.at(-1)?.id ?? null,
      timestamp: new Date().toISOString(),
      type,
    };
    if (this.#written) this.rows.push(row);
    return row;
  }

  binding(): JournalBinding {
    const binding = Object.freeze({ sessionId: this.sessionId, journalId: this.journalId });
    this.#bindings.add(binding);
    return binding;
  }

  requireBinding(binding: JournalBinding): void {
    if (!this.#written || !this.#bindings.has(binding)) {
      throw new Error(`journal ${binding.journalId} is no longer written here`);
    }
  }

  reference(binding: JournalBinding, entryId: string): EntryReference {
    this.requireBinding(binding);
    const row = this.rows.find((candidate) => candidate.id === entryId);
    if (row === undefined) throw new Error(`the journal holds no entry ${entryId}`);
    const reference = Object.freeze({ binding, entryId });
    this.#references.set(reference, JSON.stringify(row));
    return reference;
  }

  async confirm(reference: EntryReference): Promise<EntryReference> {
    const line = this.#references.get(reference);
    if (line === undefined) throw new Error("the entry reference was not made by this journal");
    for (;;) {
      this.requireBinding(reference.binding);
      if (this.#failure !== undefined) throw this.#failure;
      const row = this.rows.find((candidate) => candidate.id === reference.entryId);
      if (row === undefined || JSON.stringify(row) !== line) {
        throw new Error(`entry ${reference.entryId} changed after it was referenced`);
      }
      if (!this.#isHeld(row)) {
        this.#waiting.delete(row.id);
        for (const earlier of this.rows) {
          if (!this.#isHeld(earlier)) this.#stored.add(earlier.id);
          if (earlier === row) break;
        }
        const hand = this.#withheld.get(row.id);
        this.#withheld.delete(row.id);
        hand?.();
        return reference;
      }
      this.#waiting.set(row.id, row);
      await this.#changed.promise;
    }
  }

  /** Keeps a stored message out of the conversation until its row is first confirmed. */
  withhold(row: JournalRow, hand: () => void): void {
    this.#withheld.set(row.id, hand);
  }

  branch(): JournalRow[] {
    return this.rows.filter((row) => !this.#offBranch.has(row.id));
  }

  leaveBranch(): void {
    for (const row of this.rows) this.#offBranch.add(row.id);
  }

  cards(text: string): JournalRow[] {
    return this.rows.filter(
      (row) => row.customType === "envoy-message" && JSON.stringify(row.content).includes(text)
    );
  }

  /** Withholds the confirmation of each row `holds` picks, until it is released. */
  hold(holds: (row: JournalRow) => boolean): void {
    this.#holds = holds;
    this.#released.clear();
    this.#wake();
  }

  release(row?: JournalRow): void {
    if (row === undefined) this.#holds = undefined;
    else this.#released.add(row.id);
    this.#wake();
  }

  waiting(): JournalRow[] {
    return [...this.#waiting.values()];
  }

  fail(failure: Error | undefined): void {
    this.#failure = failure;
    this.#wake();
  }

  leave(): void {
    this.#written = false;
    this.#wake();
  }

  /** The same journal as a later process reads it: its confirmed rows, or `all` that it was given. */
  reopened(rows: "confirmed" | "all" = "confirmed"): ConfirmedJournal {
    const kept = this.rows.filter((row) => rows === "all" || this.#stored.has(row.id));
    return new ConfirmedJournal(
      JSON.parse(JSON.stringify(kept)) as JournalRow[],
      this.sessionId,
      this.journalId
    );
  }

  #isHeld(row: JournalRow): boolean {
    return this.#holds?.(row) === true && !this.#released.has(row.id);
  }

  #wake(): void {
    const changed = this.#changed;
    this.#changed = Promise.withResolvers<void>();
    changed.resolve();
  }
}

/** A row an earlier process of the session wrote at `at`. */
export function earlierRow(
  type: string,
  fields: Readonly<Record<string, unknown>>,
  at = Date.now() - 60 * 60_000
): JournalRow {
  return {
    ...fields,
    id: randomUUID(),
    parentId: null,
    timestamp: new Date(at).toISOString(),
    type,
  };
}

export function sessionMail(
  label: string,
  envelope: Readonly<Record<string, unknown>> = {}
): string {
  const digest = createHash("sha256").update(label).digest("hex").slice(0, 32);
  return JSON.stringify({
    event_id: `evt-${label}`,
    source: "agent",
    source_event_id: `source-${label}`,
    source_session: "ses_sender",
    topic: RECORDED_AGENT,
    dedupe_key: `agent.ses_sender.${digest}`,
    issued_at: Date.now(),
    payload_summary: `words ${label}`,
    trace_id: `trace-${label}`,
    ...envelope,
  });
}

export interface PersonMail {
  readonly attempt?: number;
  readonly body?: string;
  readonly event?: string;
  readonly issuedAt?: number;
  readonly message?: string;
  readonly mode?: "aside" | "btw" | "steer";
}

export function personMail(mail: PersonMail = {}): string {
  const attempt = mail.attempt ?? 1;
  const mode = mail.mode ?? "steer";
  const body = mail.body ?? "Where is the dashboard?";
  const issuedAt = mail.issuedAt ?? Date.now();
  const message = mail.message ?? RECORDED_MESSAGE;
  const person = { id: "alice", kind: "user" };
  return JSON.stringify({
    event_id: mail.event ?? `dispatch-send-${attempt}`,
    source: "dispatch",
    source_event_id: String(attempt),
    topic: RECORDED_AGENT,
    dedupe_key: `agent.${RECORDED_SESSION}.${message}:${mode}`,
    issued_at: issuedAt,
    payload_summary: body,
    trace_id: `trace-send-${attempt}`,
    payload: JSON.stringify({
      event: {
        actor: person,
        issue_key: null,
        payload: {
          author: person,
          body,
          created_at: new Date(issuedAt).toISOString(),
          deliveries: [],
          id: message,
          in_reply_to: null,
          issue_key: null,
          target: `session:${RECORDED_SESSION}`,
        },
        type: "message.created",
      },
      delivery: { attempt, mode },
    }),
  });
}

/** One attempt of a person's message, with the fields that Dispatch answers a read with. */
interface StoredAttempt {
  readonly id: string;
  readonly attempt: number;
  readonly body: string;
  readonly mode: string;
  acceptKey: string | null | undefined;
  state: "sent" | "failed";
  error: string | null;
  replied: boolean;
  withdrawn: boolean;
}

/** Dispatch's side of a person's message. It takes one accept of an attempt, as the service does. */
export class RecordedDispatch {
  readonly replies: { readonly path: string; readonly body: Record<string, unknown> }[] = [];
  /** The attempts it was asked to accept, as `<message>#<attempt>`. */
  readonly accepts: string[] = [];
  /** The messages it was asked to read. */
  readonly reads: string[] = [];
  /** Whether it answers each read of a message with an outage. */
  silent = false;
  /** What each read of a message waits for before it is answered. */
  readsWaitFor: Promise<void> | undefined;
  /** Whether it takes one attempt of a message in all, and only the latest, as the service does. */
  oncePerMessage: boolean;
  readonly #attempts: Map<string, StoredAttempt>;

  constructor(earlier?: RecordedDispatch) {
    this.oncePerMessage = earlier?.oncePerMessage ?? false;
    this.#attempts = new Map(
      [...(earlier === undefined ? [] : earlier.#attempts)].map(([key, attempt]) => [
        key,
        { ...attempt },
      ])
    );
  }

  stores(raw: string): StoredAttempt | undefined {
    const { payload } = JSON.parse(raw) as { readonly payload?: string };
    if (payload === undefined) return undefined;
    const { event, delivery } = JSON.parse(payload) as {
      readonly event: { readonly payload: { readonly id: string; readonly body: string } };
      readonly delivery?: { readonly attempt: number; readonly mode: string };
    };
    if (delivery === undefined) return undefined;
    const { id, body } = event.payload;
    const key = `${id}#${delivery.attempt}`;
    const kept = this.#attempts.get(key);
    const stored: StoredAttempt = {
      acceptKey: undefined,
      state: "sent",
      error: null,
      replied: false,
      withdrawn: false,
      ...kept,
      id,
      body,
      ...delivery,
    };
    this.#attempts.set(key, stored);
    return stored;
  }

  /** Stores a message that an earlier process of the session had accepted. */
  storesAccepted(raw: string): void {
    const stored = this.stores(raw);
    if (stored !== undefined) stored.acceptKey = "an earlier process";
  }

  /** Stores a message whose attempt failed before any session accepted it. */
  storesFailed(raw: string, error: string): void {
    const stored = this.stores(raw);
    if (stored !== undefined) Object.assign(stored, { state: "failed", error });
  }

  /** Takes a Stop's answer, which marks each message it names. */
  takesStop(withdrawn: readonly string[]): void {
    for (const id of withdrawn) {
      const latest = this.#of(id).at(-1);
      if (latest !== undefined) latest.withdrawn = true;
    }
  }

  #of(id: string): StoredAttempt[] {
    return [...this.#attempts.values()]
      .filter((attempt) => attempt.id === id)
      .sort((left, right) => left.attempt - right.attempt);
  }

  #refusal(stored: StoredAttempt, key: string | null): string | undefined {
    const sent = this.oncePerMessage ? this.#of(stored.id) : [stored];
    const taken = sent.find(({ acceptKey }) => acceptKey !== undefined);
    if (taken !== undefined) {
      return taken === stored && taken.acceptKey === key ? undefined : "ACCEPT_ALREADY_ACCEPTED";
    }
    if (sent.at(-1) !== stored) return "ACCEPT_SUPERSEDED";
    return stored.state === "failed" ? "ACCEPT_FAILED" : undefined;
  }

  #accept(
    id: string,
    attempt: number,
    key: string | null,
    headers: Record<string, string>
  ): Response {
    this.accepts.push(`${id}#${attempt}`);
    const stored = this.#attempts.get(`${id}#${attempt}`);
    if (stored === undefined) {
      return Response.json({ code: "NOT_FOUND", error: "no attempt" }, { status: 404, headers });
    }
    const code = this.#refusal(stored, key);
    if (code !== undefined) {
      return Response.json({ code, error: "not accepted" }, { status: 409, headers });
    }
    stored.acceptKey = key;
    return Response.json({ ...this.#row(stored), body: stored.body }, { headers });
  }

  #row(stored: StoredAttempt) {
    const at = new Date().toISOString();
    const accepted = stored.acceptKey !== undefined;
    return {
      accepted_as: accepted ? "user_turn" : null,
      accepted_at: accepted ? at : null,
      attempt: stored.attempt,
      created_at: at,
      delivery: stored.mode,
      duplicate: false,
      envelope_id: null,
      error: stored.error,
      message_id: stored.id,
      reply_id: stored.replied ? "66666666-6666-4666-8666-666666666666" : null,
      requested_by: { id: "alice", kind: "user" },
      session_id: RECORDED_SESSION,
      state: stored.state,
      ...(stored.withdrawn && { withdrawn_at: at }),
    };
  }

  async #read(id: string, headers: Record<string, string>): Promise<Response> {
    this.reads.push(id);
    await this.readsWaitFor;
    if (this.silent) {
      return Response.json({ code: "UNAVAILABLE", error: "no answer" }, { status: 503, headers });
    }
    const sent = this.#of(id);
    const latest = sent.at(-1);
    if (latest === undefined) {
      return Response.json({ code: "NOT_FOUND", error: "no message" }, { status: 404, headers });
    }
    const message = {
      author: { id: "alice", kind: "user" },
      body: latest.body,
      broadcast_id: null,
      created_at: new Date().toISOString(),
      deleted_at: null,
      deleted_by: null,
      deliveries: sent.map((attempt) => this.#row(attempt)),
      edited_at: null,
      id,
      in_reply_to: null,
      issue_key: null,
      reply_block: null,
      target: `session:${RECORDED_SESSION}`,
    };
    return Response.json({ message, replies: [] }, { headers });
  }

  #reply(
    path: string,
    id: string,
    body: Record<string, unknown>,
    headers: Record<string, string>
  ): Response {
    this.replies.push({ path, body });
    const stored = this.#attempts.get(`${id}#${body.attempt}`);
    if (stored !== undefined && !stored.replied) {
      if (typeof body.error !== "string") {
        Object.assign(stored, { replied: true, state: "sent", error: null });
      } else if (stored.state !== "failed") {
        Object.assign(stored, { state: "failed", error: body.error });
      }
    }
    return Response.json({}, { status: 201, headers });
  }

  answer(url: URL, init: RequestInit | undefined): Response | Promise<Response> | undefined {
    const path = /^\/api\/v1\/messages\/([^/]+)(?:\/(.*))?$/.exec(url.pathname);
    const id = path?.[1];
    if (path === null || id === undefined) return undefined;
    const key = new Headers(init?.headers).get("Idempotency-Key");
    const headers: Record<string, string> = key === null ? {} : { "Idempotency-Key": key };
    const accept = /^deliveries\/(\d+)\/accept$/.exec(path[2] ?? "");
    if (accept !== null) return this.#accept(id, Number(accept[1]), key, headers);
    if (init?.method === "POST" && path[2] === "reply") {
      const body = JSON.parse(init.body?.toString() ?? "{}") as Record<string, unknown>;
      return this.#reply(url.pathname, id, body, headers);
    }
    if (path[2] === undefined) return this.#read(id, headers);
    return Response.json({ code: "NOT_FOUND", error: "no message" }, { status: 404, headers });
  }
}

/** One card that the host took. Its row and its receipt come only when the test says so. */
export interface HeldReceipt {
  /** Writes the card into the conversation, by default the one that it was sent to. */
  record(into?: ConfirmedJournal): Promise<void>;
  /** Says that the row is stored. */
  resolve(): void;
  reject(): void;
}

export interface RecordedHostOptions {
  /** False for a host whose Oh My Pi has neither confirmation call. */
  readonly confirms?: boolean;
  readonly cwd?: string;
  readonly dispatch?: RecordedDispatch;
  readonly followedAtListener?: readonly string[];
  /** What the listener waits for before it answers that the session ended. */
  readonly leaving?: Promise<void>;
  readonly roleHolder?: string;
  readonly runEphemeralTurn?: SessionContext["runEphemeralTurn"];
}

interface QueuedInput {
  readonly tag: string | undefined;
  readonly write: () => Promise<void>;
}

/** The calls by which a confirming host saves and confirms the entries of the journal it writes. */
export const confirmCalls = (journal: () => ConfirmedJournal) => ({
  confirmEntry: (reference: EntryReference) => journal().confirm(reference),
  getEntryReference: (binding: JournalBinding, id: string) => journal().reference(binding, id),
  getJournalBinding: () => journal().binding(),
  appendEntryConfirmed: async (
    binding: JournalBinding,
    customType: string,
    data?: unknown
  ): Promise<EntryReference> => {
    const written = journal();
    written.requireBinding(binding);
    const row = written.append("custom", { customType, data });
    return await written.confirm(written.reference(binding, row.id));
  },
});

/** Starts the extension on a host that keeps `first` as its session's journal. */
export async function bootRecordedHost(
  label: string,
  first: ConfirmedJournal,
  options: RecordedHostOptions = {}
) {
  const ownRow = rowCheck();
  stillOn(ownRow, "booting a session on its journal");
  process.env.DISPATCH_URL = "http://dispatch.test";
  process.env.DISPATCH_TOKEN = fixtureSecret("dsp");
  const confirms = options.confirms !== false;
  const dispatch = options.dispatch ?? new RecordedDispatch();
  const listed = new Map([[first.sessionId, new Set(options.followedAtListener)]]);
  const registrations: {
    readonly session: string;
    readonly topics: readonly string[];
    readonly confirmedGap: unknown;
  }[] = [];
  globalThis.fetch = standInFetch(async (input, init) => {
    const url = new URL(input.toString());
    const answered = dispatch.answer(url, init);
    if (answered !== undefined) return answered;
    if (init?.method === "DELETE") await options.leaving;
    const body = JSON.parse(init?.body?.toString() ?? "{}") as {
      readonly delivery?: { readonly confirmed_gap?: unknown };
      readonly dir?: string;
      readonly role?: string;
      readonly session_id?: string;
      readonly topics?: readonly string[];
    };
    const id = body.session_id ?? decodeURIComponent(url.pathname.split("/").at(-1) ?? "");
    const row = { session_id: id, machine_id: "test", dir: body.dir ?? "/tmp" };
    if (url.pathname === "/v1/interests/subscribe") {
      const topics = body.topics ?? [];
      registrations.push({ session: id, topics, confirmedGap: body.delivery?.confirmed_gap });
      const kept = listed.get(id) ?? new Set<string>();
      listed.set(id, kept);
      for (const topic of topics) kept.add(topic);
      return response({
        ...row,
        topics,
        delivery: consumerDelivery(id, { streamID: RECORDED_STREAM }),
      });
    }
    if (url.pathname === "/v1/interests/unsubscribe") {
      for (const topic of body.topics ?? []) listed.get(id)?.delete(topic);
      return response({});
    }
    if (url.pathname.startsWith("/v1/interests/")) {
      return response({ ...row, topics: [...(listed.get(id) ?? [])] });
    }
    const holder = options.roleHolder;
    if (url.pathname === "/v1/roles/set") {
      return holder === undefined
        ? response({ ...row, topics: [`notifications.role.${body.role}`] })
        : Response.json({ error: "held", role: body.role, holder }, { status: 409 });
    }
    if (url.pathname.startsWith("/v1/roles/")) {
      return holder === undefined
        ? Response.json({ error: "no live holder" }, { status: 404 })
        : response({ role: id, holder, last_seen: Date.now(), state: "live" });
    }
    return response({});
  });

  const { default: envoyExtension }: EnvoyModule = await import(
    `../extensions/envoy.ts?recorded-${label}`
  );
  stillOn(ownRow, "starting the session on its journal");
  const fixture = createPi();
  let journal = first;
  let started = false;
  let busy = false;
  let inboxes = 0;
  const queued: QueuedInput[] = [];
  let receipts: HeldReceipt[] | undefined;
  const intervals: (() => void)[] = [];
  const typed: { readonly text: string; readonly tag: string | undefined }[] = [];

  const base = sessionContext(first.sessionId, false);
  const { appendEntryConfirmed, ...confirming } = confirmCalls(() => journal);
  const sessionManager = {
    ...base.sessionManager,
    getBranch: () => journal.branch(),
    getEntries: () => [...journal.rows],
    getEntry: (id: string) => journal.rows.find((row) => row.id === id),
    getLeafId: () => journal.branch().at(-1)?.id ?? null,
    getSessionFile: () => `/sessions/${journal.sessionId}.jsonl`,
    getSessionId: () => journal.sessionId,
    ...(confirms && confirming),
  };
  const context: SessionContext = {
    ...base,
    cwd: options.cwd ?? base.cwd,
    sessionManager,
    abort: () => undefined,
    hasPendingMessages: () => queued.length > 0,
    isIdle: () => !busy,
    setInterval: (callback) => {
      intervals.push(callback);
    },
    withdrawQueued: (tags) => {
      const withdrawn = queued.flatMap(({ tag }) =>
        tag !== undefined && tags.includes(tag) ? [{ tag }] : []
      );
      for (let index = queued.length - 1; index >= 0; index -= 1) {
        const tag = queued[index]?.tag;
        if (tag !== undefined && tags.includes(tag)) queued.splice(index, 1);
      }
      return { withdrawn };
    },
    ...(options.runEphemeralTurn !== undefined && { runEphemeralTurn: options.runEphemeralTurn }),
  };
  const emit = async (name: string, event: unknown = {}): Promise<void> => {
    await fixture.handlers.get(name)?.(event, context);
  };
  const takeOrQueue = (input: QueuedInput): Promise<void> => {
    if (!busy) return input.write();
    queued.push(input);
    return Promise.resolve();
  };

  const insert = async (message: HostMessage, sendOptions: unknown, row: JournalRow) => {
    fixture.pi.sendMessage(message, sendOptions);
    const timestamp = Date.parse(row.timestamp);
    await emit("message_end", { message: { ...message, role: "custom", timestamp } });
  };
  const sendMessage = async (message: HostMessage, sendOptions: unknown): Promise<void> => {
    await takeOrQueue({
      tag: undefined,
      write: () => insert(message, sendOptions, journal.append("custom_message", { ...message })),
    });
  };
  const sendMessageConfirmed = (
    message: HostMessage,
    sendOptions: { readonly binding: JournalBinding }
  ) => {
    const admitted = Promise.withResolvers<void>();
    const durable = Promise.withResolvers<EntryReference>();
    for (const receipt of [admitted.promise, durable.promise]) receipt.catch(() => undefined);
    const { binding } = sendOptions;
    if (receipts !== undefined) {
      const sentTo = journal;
      let stored: EntryReference | undefined;
      admitted.resolve();
      receipts.push({
        record: async (into = sentTo) => {
          const row = into.append("custom_message", { ...message });
          stored = await into.confirm(into.reference(into.binding(), row.id));
          await insert(message, sendOptions, row);
        },
        resolve: () => {
          if (stored === undefined) throw new Error("no row of this card was stored");
          durable.resolve(stored);
        },
        reject: () => durable.reject(new Error("the host gave the card up")),
      });
      return { admitted: admitted.promise, durable: durable.promise };
    }
    const store = async (): Promise<void> => {
      try {
        journal.requireBinding(binding);
        const row = journal.append("custom_message", { ...message });
        const reference = journal.reference(binding, row.id);
        journal.withhold(row, () => {
          void takeOrQueue({ tag: undefined, write: () => insert(message, sendOptions, row) });
        });
        admitted.resolve();
        durable.resolve(await journal.confirm(reference));
      } catch (error) {
        admitted.reject(error);
        durable.reject(error);
      }
    };
    void store();
    return { admitted: admitted.promise, durable: durable.promise };
  };
  const sendUserInput: NonNullable<PiApi["sendUserInput"]> = async (text, sendOptions) => {
    const tag = sendOptions?.tag;
    typed.push({ text, tag });
    await takeOrQueue({
      tag,
      write: async () => {
        const message = {
          role: "user",
          content: [{ type: "text", text }],
          timestamp: Date.now(),
          ...(tag === undefined ? {} : { tag }),
        };
        journal.append("message", { message });
        await emit("message_start", { message });
        await emit("message_end", { message });
      },
    });
    return { handled: "prompt" };
  };

  await envoyExtension({
    ...fixture.pi,
    appendEntry: (customType: string, data: unknown) => {
      journal.append("custom", { customType, data });
    },
    getCommands: () => [],
    sendMessage,
    sendUserInput,
    get sendMessageConfirmed() {
      return started && confirms ? sendMessageConfirmed : undefined;
    },
    get appendEntryConfirmed() {
      return started && confirms ? appendEntryConfirmed : undefined;
    },
  } as unknown as PiApi);
  const stop = rowSessionShutdown(fixture, context);
  started = true;
  await emit("session_start");
  await settle();

  const published = (subject: string): string[] =>
    natsState.published
      .filter((packet) => packet.subject === subject)
      .map((packet) => new TextDecoder().decode(packet.data));
  const control = () => {
    const subscribed = natsState.controls.get(agentStreamControlSubject(journal.sessionId));
    if (subscribed === undefined) throw new Error("the live view was never subscribed");
    return subscribed;
  };
  let stopInbox: string | undefined;
  const stopAnswers = (inbox: string): AgentStreamInterruptAnswer[] =>
    published(inbox).map((packet) => {
      const answer = parseAgentStreamInterruptAnswer(JSON.parse(packet));
      if (answer === null) throw new Error(`invalid Stop answer ${packet}`);
      return answer;
    });

  return {
    dispatch,
    registrations,
    typed,
    journal: () => journal,
    shown: (text: string) =>
      fixture.deliveries.filter(
        ({ content, customType }) => customType === "envoy-message" && content.includes(text)
      ),
    listed: (topic: string) => listed.get(journal.sessionId)?.has(topic) === true,
    queued: (tag: string) => queued.some((input) => input.tag === tag),
    replies: published,
    settled: (inbox: string) =>
      published(inbox).filter((reply) => reply === "done" || reply === "nak"),
    relay: (
      sequence: number,
      raw: string,
      frame: {
        readonly delivered?: number;
        readonly gap?: { readonly stream_id: string; readonly sequence: number };
        readonly storedAt?: number;
        readonly subject?: string;
      } = {}
    ): string => {
      stillOn(ownRow, `relaying stored message ${sequence}`);
      dispatch.stores(raw);
      const relayed = natsState.controls.get(deliverSubject(journal.sessionId));
      if (relayed === undefined) throw new Error("the relay subject was never subscribed");
      inboxes += 1;
      const inbox = `_INBOX.recorded.${label}.${inboxes}`;
      relayed.push(raw, inbox, {
        [RelayHeader.subject]: frame.subject ?? `notifications.agent.${journal.sessionId}`,
        [RelayHeader.streamSeq]: String(sequence),
        [RelayHeader.streamID]: RECORDED_STREAM,
        [RelayHeader.delivered]: String(frame.delivered ?? 1),
        [RelayHeader.storedAt]: new Date(frame.storedAt ?? Date.now()).toISOString(),
        ...(frame.gap !== undefined && {
          [RelayHeader.gap]: "true",
          [RelayHeader.gapStreamID]: frame.gap.stream_id,
          [RelayHeader.gapStreamSeq]: String(frame.gap.sequence),
        }),
      });
      return inbox;
    },
    startTurn: async (): Promise<void> => {
      busy = true;
      control().push(JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }));
      await settle();
      await emit("agent_start");
      await settle();
    },
    abortTurn: async (): Promise<void> => {
      busy = false;
      await emit("agent_end", {
        messages: [{ role: "assistant", stopReason: "aborted", content: [] }],
      });
      await settle();
    },
    loseQueued: (tag: string): void => {
      const index = queued.findIndex((input) => input.tag === tag);
      if (index === -1) throw new Error(`the host queued nothing under ${tag}`);
      queued.splice(index, 1);
    },
    pressStop: async (): Promise<() => readonly string[]> => {
      const turn = published(agentStreamFramesSubject(journal.sessionId))
        .map((packet): unknown => JSON.parse(packet))
        .filter(isAgentStreamTurnFrame)
        .at(-1);
      if (turn?.running !== true) throw new Error("the live view shows no running turn");
      inboxes += 1;
      const inbox = `_INBOX.recorded.${label}.stop.${inboxes}`;
      stopInbox = inbox;
      const { turnId } = turn;
      control().push(
        JSON.stringify({ type: "interrupt", turnId, v: AGENT_STREAM_PROTOCOL }),
        inbox
      );
      await settle();
      return () => stopAnswers(inbox).flatMap((answer) => answer.withdrawn ?? []);
    },
    /** What the newest Stop was answered, which stays empty until its turn has ended. */
    stopAnswers: () => (stopInbox === undefined ? [] : stopAnswers(stopInbox)),
    follow: async (topic: string): Promise<void> => {
      const tool = fixture.tools.find(({ name }) => name === "envoy_subscribe");
      if (tool === undefined) throw new Error("envoy_subscribe was not registered");
      await tool.execute("", { topics: [topic] }, undefined, undefined, context);
    },
    switchTo: async (next: ConfirmedJournal, reason: "new" | "resume"): Promise<void> => {
      journal.leave();
      journal = next;
      await emit("session_switch", { reason });
      await settle();
    },
    beat: async (): Promise<void> => {
      stillOn(ownRow, "ticking the heartbeat");
      for (const interval of intervals) interval();
      await settle();
    },
    /** From here on each card's receipt stays open until the test settles it. */
    holdReceipts: (): readonly HeldReceipt[] => {
      receipts ??= [];
      return receipts;
    },
    takeReceipts: (): void => {
      receipts = undefined;
    },
    /** Ends the session while its journal can still be written, as a stop that nobody killed does. */
    shutDown: stop,
    kill: async (): Promise<void> => {
      journal.leave();
      await stop();
    },
  };
}
