import { createHash, randomUUID } from "node:crypto";
import { join } from "node:path";
import {
  AGENT_STREAM_PROTOCOL,
  type AgentStreamInterruptAnswer,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  isAgentStreamTurnFrame,
  parseAgentStreamInterruptAnswer,
  uncapturedTopicWarning,
} from "@legion/contracts";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { recordsOutage } from "@legion/envoy-client/host/records-outage";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import type { FollowListener } from "@legion/envoy-client/test/follow-answers-conformance";
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer";
import type { PiApi } from "@legion/pi-shared/pi-types";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import type { EnvoyModule } from "./envoy-module";
import {
  createPi,
  plainIntervals,
  rowSessionShutdown,
  sessionContext,
  settle,
  settleUntil,
} from "./extension-harness";
import { natsState, response, rowCheck, standInFetch, stillOn } from "./listener-stand-in";
import type { StandInEnvoy } from "./stand-in-envoy";
import type { SessionContext } from "./stand-in-host";

export const RECORDED_SESSION = "ses_recorded";
export const RECORDED_AGENT = `notifications.agent.${RECORDED_SESSION}`;
export const RECORDED_STREAM = "stream-recorded";
export const RECORDED_MESSAGE = "44444444-4444-4444-8444-444444444444";

interface LiveViewControl {
  readonly push: (data: string, inbox?: string) => void;
}

export interface JournalRow {
  readonly id: string;
  readonly parentId: string | null;
  readonly timestamp: string;
  readonly type: string;
  readonly [field: string]: unknown;
}

interface HostMessage {
  readonly customType: string;
  readonly content: string;
  readonly display: boolean;
  readonly details?: Readonly<Record<string, unknown>>;
  readonly tag?: string;
}

export class ConfirmedJournal {
  readonly rows: JournalRow[];
  readonly #stored = new Set<string>();
  readonly #offBranch = new Set<string>();
  readonly #released = new Set<string>();
  readonly #waiting = new Map<string, JournalRow>();
  #holds: ((row: JournalRow) => boolean) | undefined;
  #failure: Error | undefined;
  #fails: (row: Readonly<Record<string, unknown>>) => boolean = () => true;
  #failsReads: (() => boolean) | undefined;
  #branchFailure: Error | undefined;
  #refusals = 0;
  #written = true;
  #changed = Promise.withResolvers<void>();

  constructor(
    rows: readonly JournalRow[] = [],
    readonly sessionId = RECORDED_SESSION
  ) {
    this.rows = [...rows];
    for (const row of rows) this.#stored.add(row.id);
  }

  get journalId(): string {
    return this.sessionId;
  }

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

  async save(): Promise<void> {
    while (this.#written) {
      const next = this.rows.find((row) => !this.#stored.has(row.id));
      if (next === undefined) return;
      this.refuse(next);
      if (this.#isHeld(next)) {
        this.#waiting.set(next.id, next);
        await this.#changed.promise;
        continue;
      }
      this.#waiting.delete(next.id);
      this.#stored.add(next.id);
    }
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

  fail(
    failure: Error | undefined,
    fails: (row: Readonly<Record<string, unknown>>) => boolean = () => true
  ): void {
    this.#failure = failure;
    this.#fails = fails;
    this.#wake();
  }

  refuse(row: Readonly<Record<string, unknown>>): void {
    if (this.#failure !== undefined && this.#fails(row)) throw this.refusal(this.#failure);
  }

  failReads(fails: (() => boolean) | undefined): void {
    this.#failsReads = fails;
  }

  failBranch(failure: Error | undefined): void {
    this.#branchFailure = failure;
  }

  readBranch(): JournalRow[] {
    if (this.#branchFailure !== undefined) throw this.#branchFailure;
    return this.branch();
  }

  isReadable(): boolean {
    return this.#failsReads?.() !== true;
  }

  refusal(failure = new Error("the journal could not be read")): Error {
    this.#refusals += 1;
    return failure;
  }

  refusals(): number {
    return this.#refusals;
  }

  leave(): void {
    this.#written = false;
    this.#wake();
  }

  reopened(rows: "confirmed" | "all" = "confirmed"): ConfirmedJournal {
    const kept = this.rows.filter((row) => rows === "all" || this.#stored.has(row.id));
    return new ConfirmedJournal(JSON.parse(JSON.stringify(kept)) as JournalRow[], this.sessionId);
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

export const untoldOutage = () => recordsOutage({ show: () => undefined, stopping: () => true });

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
  readonly editedAt?: string;
  readonly event?: string;
  readonly issuedAt?: number;
  readonly message?: string;
  readonly mode?: "aside" | "btw" | "steer";
  readonly post?: boolean;
  readonly session?: string;
}

export function personMail(mail: PersonMail = {}): string {
  const attempt = mail.attempt ?? 1;
  const mode = mail.mode ?? "steer";
  const body = mail.body ?? "Where is the dashboard?";
  const issuedAt = mail.issuedAt ?? Date.now();
  const message = mail.message ?? RECORDED_MESSAGE;
  const person = { id: "alice", kind: "user" };
  const session = mail.session ?? RECORDED_SESSION;
  const target = `session:${session}`;
  const post = mail.post === true;
  const owner = post
    ? {
        artifact_id: null,
        artifact_name: "",
        ask_id: null,
        direct_session_id: session,
        mentions: [{ target, delivery: mode, session_id: session }],
        reply_to: null,
      }
    : { in_reply_to: null, target };
  return JSON.stringify({
    event_id: mail.event ?? `dispatch-send-${attempt}`,
    source: "dispatch",
    source_event_id: String(attempt),
    topic: `notifications.agent.${session}`,
    dedupe_key: `agent.${session}.${message}:${mode}`,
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
          ...(mail.editedAt !== undefined && { edited_at: mail.editedAt }),
          id: message,
          issue_key: null,
          ...owner,
        },
        type: post ? "comment.created" : "message.created",
      },
      delivery: { attempt, mode, ...(post && { comment_id: message, target }) },
    }),
  });
}

interface ListenerRequest {
  readonly delivery?: { readonly confirmed_gap?: unknown };
  readonly dir?: string;
  readonly role?: string;
  readonly session_id?: string;
  readonly topic?: string;
  readonly topics?: readonly string[];
}

export interface RecordedHostOptions {
  readonly abort?: () => void;
  readonly dropsCardTags?: boolean;
  readonly tellsSaves?: boolean;
  readonly cwd?: string;
  readonly database?: ReadonlyMap<string, string>;
  readonly dispatch?: RecordedDispatch;
  readonly followedAtListener?: readonly string[];
  readonly leaving?: Promise<void>;
  readonly meets?: (
    path: string,
    request: ListenerRequest
  ) => Promise<Response | undefined> | undefined;
  readonly mode?: "rpc";
  readonly native?: StandInEnvoy;
  readonly pendingWork?: () => {
    readonly turnRunning: boolean;
    readonly backgroundJobs: number;
    readonly earliestWakeup: string | null;
  };
  readonly refusesRegistrations?: () => boolean;
  readonly listener?: FollowListener;
  readonly roleHolder?: string;
  readonly runEphemeralTurn?: SessionContext["runEphemeralTurn"];
  readonly sendUserInput?: PiApi["sendUserInput"];
  readonly serverAheadMs?: number;
  readonly sessionDirectory?: string;
  readonly subagentDirect?: boolean;
  readonly uncaptured?: readonly string[];
}

export async function useTool(
  { tools }: Pick<ReturnType<typeof createPi>, "tools">,
  context: SessionContext,
  name: string,
  parameters: Record<string, unknown>,
  signal?: AbortSignal
) {
  const tool = tools.find((each) => each.name === name);
  if (tool === undefined) throw new Error(`${name} was not registered`);
  return await tool.execute("", parameters, signal, undefined, context);
}

export async function bootSubagent(
  label: string,
  sessionDirectory: string,
  journal?: ConfirmedJournal
) {
  const { default: envoyExtension }: EnvoyModule = await import(
    `../extensions/envoy.ts?subagent-${label}`
  );
  const child = createPi();
  const base = sessionContext(journal?.sessionId ?? "ses_child", false);
  const getSessionFile = () => join(sessionDirectory, RECORDED_SESSION, "Scout.jsonl");
  const context = {
    ...base,
    sessionManager: {
      ...base.sessionManager,
      getSessionFile,
      ...(journal === undefined
        ? {}
        : { getEntries: () => journal.rows, flushSyncThenConfirm: () => journal.save() }),
    },
  };
  await envoyExtension({
    ...child.pi,
    appendEntry(customType: string, data: unknown) {
      child.pi.appendEntry(customType, data);
      journal?.append("custom", { customType, data });
    },
    sendMessage(message: HostMessage, options: unknown) {
      child.pi.sendMessage(message, options);
      if (journal === undefined) return;
      journal.append("custom_message", { ...message });
      return child.handlers.get("message_end")?.(
        { message: { ...message, role: "custom" } },
        context
      );
    },
  } as unknown as PiApi);
  const stop = rowSessionShutdown(child, context);
  await child.handlers.get("session_start")?.({}, context);
  return {
    use: (name: string, parameters: Record<string, unknown>, signal?: AbortSignal) =>
      useTool(child, context, name, parameters, signal),
    shown: (text: string) => child.deliveries.filter(({ content }) => content.includes(text)),
    stop,
  };
}

export const NO_HOLDER = "no holder for role reviewer";

interface QueuedInput {
  readonly kind: "card" | "typed";
  readonly tag: string | undefined;
  readonly write: () => Promise<void>;
}

export async function bootRecordedHost(
  label: string,
  first: ConfirmedJournal,
  options: RecordedHostOptions = {}
) {
  const ownRow = rowCheck();
  stillOn(ownRow, "booting a session on its journal");
  process.env.DISPATCH_URL = "http://dispatch.test";
  process.env.DISPATCH_TOKEN = fixtureSecret("dsp");
  const tellsSaves = options.tellsSaves !== false;
  const { database, sessionDirectory = "/sessions" } = options;
  const dispatch = options.dispatch ?? new RecordedDispatch();
  const listed = new Map([[first.sessionId, new Set(options.followedAtListener)]]);
  const registrations: {
    readonly session: string;
    readonly topics: readonly string[];
    readonly confirmedGap: unknown;
  }[] = [];
  const releases: string[] = [];
  const publishedTo: string[] = [];
  const leftAtListener: (readonly string[])[] = [];
  const answerCall: Parameters<typeof standInFetch>[0] = async (input, init) => {
    const url = new URL(input.toString());
    const answered = dispatch.answer(url, init);
    if (answered !== undefined) return answered;
    const body = JSON.parse(init?.body?.toString() ?? "{}") as ListenerRequest;
    const met = options.meets?.(url.pathname, body);
    if (met !== undefined) {
      const refusal = await met;
      if (refusal !== undefined) return refusal;
    }
    if (init?.method === "DELETE") {
      await options.leaving;
      await options.listener?.leave();
    }
    const id = body.session_id ?? decodeURIComponent(url.pathname.split("/").at(-1) ?? "");
    const row = { session_id: id, machine_id: "test", dir: body.dir ?? "/tmp" };
    if (url.pathname === "/v1/interests/subscribe") {
      if (options.refusesRegistrations?.() === true) {
        return Response.json({ error: "the listener takes no registration" }, { status: 400 });
      }
      const topics = body.topics ?? [];
      const failure = options.listener?.failure(topics);
      if (failure !== undefined) return failure;
      registrations.push({ session: id, topics, confirmedGap: body.delivery?.confirmed_gap });
      const kept = listed.get(id) ?? new Set<string>();
      listed.set(id, kept);
      for (const topic of topics) kept.add(topic);
      return response({
        ...row,
        topics,
        delivery: consumerDelivery(id, { streamID: RECORDED_STREAM }),
        ...(options.subagentDirect && { subagent_direct: true }),
        warnings: [
          ...(options.listener?.warnings(id).warnings ?? []),
          ...topics
            .filter((topic) => options.uncaptured?.includes(topic))
            .map((topic) => uncapturedTopicWarning(topic, id)),
        ],
      });
    }
    if (url.pathname === "/v1/interests/unsubscribe") {
      const failure = options.listener?.failure();
      if (failure !== undefined) return failure;
      for (const topic of body.topics ?? []) listed.get(id)?.delete(topic);
      releases.push(...(body.topics ?? []));
      leftAtListener.push([...(listed.get(id) ?? [])]);
      return response({});
    }
    if (url.pathname.startsWith("/v1/interests/")) {
      return response({ ...row, topics: [...(listed.get(id) ?? [])] });
    }
    if (url.pathname === "/v1/messages/publish") {
      if (body.topic !== undefined) publishedTo.push(body.topic);
      return Response.json({ error: NO_HOLDER, reason: "unclaimed" }, { status: 404 });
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
  };
  globalThis.fetch = standInFetch(async (input, init) => {
    const answered = await answerCall(input, init);
    const { serverAheadMs } = options;
    if (serverAheadMs !== undefined) {
      answered.headers.set("Date", new Date(Date.now() + serverAheadMs).toUTCString());
    }
    return answered;
  });

  const { default: envoyExtension }: EnvoyModule = await import(
    `../extensions/envoy.ts?recorded-${label}`
  );
  stillOn(ownRow, "starting the session on its journal");
  const fixture = createPi();
  let journal = first;
  const { native } = options;
  if (native !== undefined) native.session = first.sessionId;
  let aborts = 0;
  let busy = false;
  let inboxes = 0;
  let compaction: PromiseWithResolvers<void> | undefined;
  const queued: QueuedInput[] = [];
  const taken = new Set<string>();
  const takenByRun = new Set<string>();
  const intervals: (() => void)[] = [];
  const typed: { readonly text: string; readonly tag: string | undefined }[] = [];
  const onDisk = new Set<string>();

  const base = sessionContext(first.sessionId, false);
  const sessionManager = {
    ...base.sessionManager,
    getBranch: () => journal.readBranch(),
    getEntries: () => [...journal.rows],
    getEntry: (id: string) => journal.rows.find((row) => row.id === id),
    getLeafId: () => {
      if (!journal.isReadable()) throw journal.refusal();
      return journal.branch().at(-1)?.id ?? null;
    },
    getSessionFile: () => join(sessionDirectory, `${journal.sessionId}.jsonl`),
    ...(database !== undefined && {
      getStorage: () => ({
        readText: async (path: string) => {
          const text = database.get(path);
          if (text === undefined) throw new Error(`the database has no ${path}`);
          return text;
        },
      }),
    }),
    getSessionId: () => journal.sessionId,
    ensureOnDisk: async () => {
      onDisk.add(journal.sessionId);
    },
    ...(tellsSaves && {
      flushSyncThenConfirm: async () => {
        if (onDisk.has(journal.sessionId)) await journal.save();
      },
    }),
  };
  const context: SessionContext = {
    ...base,
    cwd: options.cwd ?? base.cwd,
    sessionManager,
    abort: () => {
      aborts += 1;
      options.abort?.();
    },
    ...(options.mode !== undefined && { mode: options.mode }),
    hasPendingMessages: () => compaction === undefined && queued.length > 0,
    isIdle: () => !busy,
    setInterval: (callback) => {
      intervals.push(callback);
    },
    withdrawQueued: (tags, withdrawal) => {
      const withdrawn = queued.flatMap(({ tag }) =>
        tag !== undefined && tags.includes(tag) ? [{ tag }] : []
      );
      if (withdrawal?.forInterrupt === true) {
        for (const tag of tags) if (takenByRun.delete(tag)) withdrawn.push({ tag });
      }
      for (let index = queued.length - 1; index >= 0; index -= 1) {
        const tag = queued[index]?.tag;
        if (tag !== undefined && tags.includes(tag)) queued.splice(index, 1);
      }
      return { withdrawn, taken: tags.filter((tag) => taken.has(tag) || takenByRun.has(tag)) };
    },
    ...(options.dropsCardTags !== true && { withdrawsQueuedCards: true as const }),
    ...(options.runEphemeralTurn !== undefined && { runEphemeralTurn: options.runEphemeralTurn }),
    ...(options.pendingWork !== undefined && { pendingWork: options.pendingWork }),
  };
  const endRun = (): void => {
    busy = false;
    taken.clear();
    takenByRun.clear();
  };
  const moveTo = (next: ConfirmedJournal): void => {
    journal.leave();
    queued.length = 0;
    endRun();
    journal = next;
    if (native !== undefined) native.session = next.sessionId;
  };
  const emit = async (name: string, event: unknown = {}): Promise<void> => {
    await fixture.handlers.get(name)?.(event, context);
  };
  const finishSwitch = async (next: ConfirmedJournal, reason: "new" | "resume"): Promise<void> => {
    if (journal !== next) moveTo(next);
    await emit("session_switch", { reason });
    await settle();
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
  const sendMessage = async (sent: HostMessage, sendOptions: unknown): Promise<void> => {
    const { tag, ...untagged } = sent;
    const keepsTag = options.dropsCardTags !== true;
    const message: HostMessage = keepsTag ? sent : untagged;
    await takeOrQueue({
      kind: "card",
      tag: keepsTag ? tag : undefined,
      write: () => insert(message, sendOptions, journal.append("custom_message", { ...message })),
    });
  };
  const sendUserInput: NonNullable<PiApi["sendUserInput"]> = async (text, sendOptions) => {
    const tag = sendOptions?.tag;
    typed.push({ text, tag });
    if (compaction !== undefined) await compaction.promise;
    await takeOrQueue({
      kind: "typed",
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
    return { handled: text.startsWith("/skill:") ? "skill" : "prompt" };
  };

  await envoyExtension(
    {
      ...fixture.pi,
      ...(database !== undefined && {
        pi: {
          findSessionFiles: async (id: string) =>
            [...database.keys()].filter((path) => path.endsWith(`${id}.jsonl`)),
        },
      }),
      ...(options.pendingWork !== undefined && { agents: { list: () => [] } }),
      appendEntry: (customType: string, data: unknown) => {
        if (!tellsSaves) journal.refuse({ customType });
        journal.append("custom", { customType, data });
      },
      getCommands: () => [],
      sendMessage,
      sendUserInput: options.sendUserInput ?? sendUserInput,
    } as unknown as PiApi,
    native?.nativePath
  );
  const stop = rowSessionShutdown(fixture, context);
  await emit("session_start");
  await settle();

  const published = (subject: string): string[] => [
    ...natsState.published
      .filter((packet) => packet.subject === subject)
      .map((packet) => new TextDecoder().decode(packet.data)),
    ...(native?.sent(subject) ?? []),
  ];
  const openControl = (): LiveViewControl | undefined =>
    native?.isInUse() === true
      ? { push: (data, inbox) => native.order(data, inbox) }
      : natsState.controls.get(agentStreamControlSubject(journal.sessionId));
  const control = (): LiveViewControl => {
    const subscribed = openControl();
    if (subscribed === undefined) throw new Error("the live view was never subscribed");
    return subscribed;
  };
  const leaveQueue = (tag: string): void => {
    const index = queued.findIndex((input) => input.tag === tag);
    if (index === -1) throw new Error(`the host queued nothing under ${tag}`);
    queued.splice(index, 1);
  };
  const abortTurn = async (): Promise<void> => {
    endRun();
    await emit("agent_end", {
      messages: [{ role: "assistant", stopReason: "aborted", content: [] }],
    });
    await settle();
  };
  let stopInbox: string | undefined;
  const stopAnswers = (inbox: string): AgentStreamInterruptAnswer[] =>
    published(inbox).map((packet) => {
      const answer = parseAgentStreamInterruptAnswer(JSON.parse(packet));
      if (answer === null) throw new Error(`invalid Stop answer ${packet}`);
      return answer;
    });

  const shown = (text: string) =>
    fixture.deliveries.filter(
      ({ content, customType }) => customType === "envoy-message" && content.includes(text)
    );

  return {
    dispatch,
    registrations,
    releases,
    leftAtListener,
    typed,
    aborts: () => aborts,
    journal: () => journal,
    shown,
    shownBesideWakes: () =>
      shown("").filter(({ content }) => !content.includes("arrived with no turn to read")),
    listed: (topic: string) => listed.get(journal.sessionId)?.has(topic) === true,
    listedTopics: (): readonly string[] => [...(listed.get(journal.sessionId) ?? [])],
    queued: (tag: string) => queued.some((input) => input.tag === tag),
    queuedCards: () => queued.filter(({ kind }) => kind === "card").length,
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
        readonly stream?: string;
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
        [RelayHeader.streamID]: frame.stream ?? RECORDED_STREAM,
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
    startTurn: async (
      request: "announced" | "answered" | "not sent" = "announced"
    ): Promise<void> => {
      busy = true;
      const watch = async (): Promise<void> => {
        control().push(JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }));
        await settle();
      };
      await settleUntil(() => openControl() !== undefined);
      await watch();
      const frames = agentStreamFramesSubject(journal.sessionId);
      await settleUntil(() => published(frames).length > 0, watch);
      await emit("agent_start");
      if (request === "announced") await emit("before_provider_request");
      if (request === "answered") {
        await emit("message_start", { message: { role: "assistant", content: [] } });
      }
      await settle();
    },
    step: async (): Promise<void> => {
      const steer = queued.findIndex(({ kind }) => kind === "typed");
      const steered = steer === -1 ? [] : queued.splice(steer, 1);
      const cards = queued.filter(({ kind }) => kind === "card");
      queued.splice(0, queued.length, ...queued.filter(({ kind }) => kind === "typed"));
      for (const input of [...steered, ...cards]) await input.write();
      await settle();
    },
    endTurn: async (): Promise<void> => {
      for (const input of queued.splice(0)) await input.write();
      endRun();
      await emit("agent_end", {
        messages: [{ role: "assistant", stopReason: "stop", content: [] }],
      });
      await settle();
    },
    abortTurn,
    cutForCompaction: async (): Promise<void> => {
      compaction = Promise.withResolvers<void>();
      await abortTurn();
    },
    endCompaction: async (): Promise<void> => {
      compaction?.resolve();
      compaction = undefined;
      for (const input of queued.splice(0)) await input.write();
      await settle();
    },
    dropQueuedCards: (): void => {
      queued.splice(0, queued.length, ...queued.filter(({ kind }) => kind === "typed"));
    },
    dropQueued: leaveQueue,
    loseQueued: (tag: string): void => {
      leaveQueue(tag);
      taken.add(tag);
    },
    takeIntoRun: (tag: string): void => {
      leaveQueue(tag);
      takenByRun.add(tag);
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
    stopAnswers: () => (stopInbox === undefined ? [] : stopAnswers(stopInbox)),
    publishedTo,
    getRole: (role: string) => useTool(fixture, context, "envoy_role_get", { role }),
    publish: (topic: string) =>
      useTool(fixture, context, "envoy_publish", { topic, message: "done" }),
    callTool: (name: string, parameters: Record<string, unknown>) =>
      useTool(fixture, context, name, parameters),
    follow: (topic: string | readonly string[], signal?: AbortSignal) =>
      useTool(fixture, context, "envoy_subscribe", { topics: [topic].flat() }, signal),
    unfollow: (topic: string, signal?: AbortSignal) =>
      useTool(fixture, context, "envoy_unsubscribe", { topics: [topic] }, signal),
    announceSwitch: (reason: "new" | "resume"): Promise<void> =>
      emit("session_before_switch", { reason }),
    takeRole: (role: string) => useTool(fixture, context, "envoy_role_set", { role }),
    moveTo,
    finishSwitch,
    switchTo: async (next: ConfirmedJournal, reason: "new" | "resume"): Promise<void> => {
      if (native !== undefined) await emit("session_before_switch", { reason });
      await finishSwitch(next, reason);
    },
    beat: async (): Promise<void> => {
      stillOn(ownRow, "ticking the heartbeat");
      for (const interval of [...intervals, ...plainIntervals()]) interval();
      await settle();
    },
    shutDown: stop,
    kill: async (): Promise<void> => {
      journal.leave();
      await stop();
    },
  };
}
