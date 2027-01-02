import path from "node:path";
import { isMainThread } from "node:worker_threads";
import type { ConsumerFrame } from "@legion/envoy-client/consumer-delivery";
import type { RenderInboundResult } from "@legion/envoy-client/delivery";
import { type HandledIdentity, HandledIdentitySchema } from "@legion/envoy-client/host/identity";
import type { OwnSendsAs } from "@legion/envoy-client/host/own-sends";
import type { RegistrationAnswer } from "@legion/envoy-client/host/session-registry";
import {
  type ChildRefusal,
  ChildRefusedError,
  childRefusalOf,
  isChildRefusal,
} from "./ended-subagent-mail";
import type { FollowSaves } from "./follow-saves";

export type SubagentTopicFrame = Pick<ConsumerFrame, "data" | "subject" | "streamID" | "streamSeq">;

type SubagentDirectRender = RenderInboundResult & {
  readonly subagentIdentity?: HandledIdentity;
  readonly mayBeRepeat?: boolean;
};

interface SubagentFollow {
  readonly since: number;
  askedAt: number;
  isAsked: boolean;
}

export interface SubagentTopicTarget {
  readonly topics: Map<string, SubagentFollow>;
  readonly open: () => boolean;
  /** `writtenLate` is called when the message is written after the returned promise rejected. */
  readonly deliver: (
    frame: SubagentTopicFrame,
    direct?: SubagentDirectRender,
    writtenLate?: () => Promise<void>
  ) => void | Promise<void>;
  readonly notice?: (text: string) => void;
}

export interface SubagentTopicRelay {
  subscribe(
    target: SubagentTopicTarget,
    named: readonly string[],
    saves?: FollowSaves,
    askedAt?: number
  ): Promise<{
    readonly answer: RegistrationAnswer;
    readonly added: string[];
    readonly already: string[];
    readonly refused: ReadonlyMap<string, string>;
  }>;
  directAddress(
    target: SubagentTopicTarget,
    childID: string,
    saves?: FollowSaves
  ): Promise<string | undefined>;
  attachDirect(target: SubagentTopicTarget, childID: string): void;
  detachDirect(target: SubagentTopicTarget, childID: string): Promise<void>;
  ownSends?(): OwnSendsAs | undefined;
  unsubscribe(
    target: SubagentTopicTarget,
    named: readonly string[],
    saves?: FollowSaves
  ): Promise<string[]>;
  subagentEvent?(channel: string, data: unknown): void;
}

interface EnvoySessionRecord {
  readonly sessionID: string;
  readonly owner: object;
  readonly topicRelay?: SubagentTopicRelay;
}

const ENVOY_SESSIONS = Symbol.for("legion.pi-envoy.envoy-session");

const RECORD_OWNERS = Symbol.for("legion.pi-envoy.envoy-session.record-owners");

interface RecordOwners {
  readonly owners: Map<string, object>;
  readonly heldIDs: Map<object, readonly string[]>;
  readonly heldKeys: Map<object, readonly string[]>;
}

const MAIN_THREAD_RESOLVER = Symbol.for("legion.pi-envoy.envoy-session.main-thread");

const CHANNEL = "legion.pi-envoy.envoy-session";

const MAIN_THREAD_ANSWER_MS = 2_000;

export interface HostAgentRef {
  readonly id: string;
  readonly kind: string;
  readonly parentId?: string;
  readonly ancestors?: readonly string[];
  readonly history?: { readonly rootSessionId?: string };
  readonly session: { readonly sessionManager: { getSessionId(): string } } | null;
  readonly sessionFile: string | null;
}

interface MainThreadResolver {
  readonly channel: BroadcastChannel;
  readonly workerLinks: WorkerDirectLinks;
  hostRoster: () => Iterable<HostAgentRef>;
}

interface GlobalEnvoySessionStore {
  [ENVOY_SESSIONS]?: Map<string, EnvoySessionRecord>;
  [RECORD_OWNERS]?: RecordOwners;
  [MAIN_THREAD_RESOLVER]?: MainThreadResolver;
}

const store = globalThis as unknown as GlobalEnvoySessionStore;

function recordedSessions(): Map<string, EnvoySessionRecord> {
  const existing = store[ENVOY_SESSIONS];
  if (existing !== undefined) return existing;
  const created = new Map<string, EnvoySessionRecord>();
  store[ENVOY_SESSIONS] = created;
  return created;
}

function recordOwners(): RecordOwners {
  const existing = store[RECORD_OWNERS];
  if (existing !== undefined) return existing;
  const created: RecordOwners = { owners: new Map(), heldIDs: new Map(), heldKeys: new Map() };
  store[RECORD_OWNERS] = created;
  return created;
}

interface Ask {
  readonly kind: "ask";
  readonly id: string;
  readonly sessionFile: string | null;
  readonly sessionID: string;
}

type Answer =
  | { readonly kind: "answer"; readonly id: string; readonly session: string }
  | { readonly kind: "answer"; readonly id: string; readonly error: string };

function isAsk(data: unknown): data is Ask {
  return (
    typeof data === "object" &&
    data !== null &&
    "kind" in data &&
    data.kind === "ask" &&
    "id" in data &&
    typeof data.id === "string" &&
    "sessionFile" in data &&
    (typeof data.sessionFile === "string" || data.sessionFile === null) &&
    "sessionID" in data &&
    typeof data.sessionID === "string"
  );
}

function isAnswer(data: unknown): data is Answer {
  return (
    typeof data === "object" &&
    data !== null &&
    "kind" in data &&
    data.kind === "answer" &&
    "id" in data &&
    typeof data.id === "string" &&
    (("session" in data && typeof data.session === "string") ||
      ("error" in data && typeof data.error === "string"))
  );
}

export interface WorkerDirectReplyLink {
  address(): Promise<string>;
  /** Waits for each write under way, so its caller settles them first. */
  close(): Promise<void>;
}

interface WorkerDirectRequest {
  readonly kind: "direct-attach" | "direct-address" | "direct-close";
  readonly linkID: string;
  readonly requestID: number;
  readonly sessionFile: string | null;
  readonly childID: string;
}

interface MainWorkerDirectLink {
  readonly owner: object;
  readonly childID: string;
  readonly channel: BroadcastChannel;
  readonly target: SubagentTopicTarget;
  readonly relay: SubagentTopicRelay;
  stop(): void;
  dispose(): void;
}

type WorkerDirectLinks = Map<string, MainWorkerDirectLink | null>;

type DirectResult =
  | { readonly value: string }
  | { readonly error: string; readonly childRefusal?: ChildRefusal | undefined };
type DirectWaiters = Map<number, PromiseWithResolvers<string>>;

const WORKER_ADDRESS_MS = 10_000;
const WORKER_DELIVERY_MS = 5_000;
const WORKER_CLOSE_MS = 1_000;
const LINK_CLOSED = "the worker reply link closed";

function isRequestID(id: unknown): id is number {
  return typeof id === "number" && Number.isSafeInteger(id) && id > 0;
}

function isWorkerDirectRequest(data: unknown): data is WorkerDirectRequest {
  return (
    typeof data === "object" &&
    data !== null &&
    "kind" in data &&
    (data.kind === "direct-attach" ||
      data.kind === "direct-address" ||
      data.kind === "direct-close") &&
    "linkID" in data &&
    typeof data.linkID === "string" &&
    /^[\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12}$/.test(data.linkID) &&
    "requestID" in data &&
    isRequestID(data.requestID) &&
    "childID" in data &&
    typeof data.childID === "string" &&
    "sessionFile" in data &&
    (typeof data.sessionFile === "string" || data.sessionFile === null)
  );
}

function workerDirectChannel(linkID: string): BroadcastChannel {
  const channel = new BroadcastChannel(`${CHANNEL}.direct.${linkID}`);
  channel.unref();
  return channel;
}

function acceptDirectResult(data: unknown, kind: string, waiters: DirectWaiters): void {
  if (
    typeof data !== "object" ||
    data === null ||
    !("kind" in data) ||
    data.kind !== kind ||
    !("requestID" in data) ||
    !isRequestID(data.requestID)
  ) {
    return;
  }
  const { requestID } = data;
  const error = "error" in data ? data.error : undefined;
  const value = "value" in data ? data.value : undefined;
  if (
    error === undefined
      ? typeof value !== "string"
      : typeof error !== "string" || value !== undefined
  ) {
    return;
  }
  const waiter = waiters.get(requestID);
  if (waiter === undefined) return;
  waiters.delete(requestID);
  const refusal = "childRefusal" in data ? data.childRefusal : undefined;
  if (typeof error === "string") {
    waiter.reject(isChildRefusal(refusal) ? new ChildRefusedError(refusal) : new Error(error));
  } else if (typeof value === "string") waiter.resolve(value);
}

function rejectDirectWaiters(waiters: DirectWaiters, error: Error): void {
  for (const waiter of waiters.values()) waiter.reject(error);
  waiters.clear();
}

async function waitForDirectResult(
  waiters: DirectWaiters,
  requestID: number,
  send: () => void,
  timeoutMs: number,
  timedOut: () => Error,
  late?: PromiseWithResolvers<string>
): Promise<string> {
  const waiter = Promise.withResolvers<string>();
  waiters.set(requestID, waiter);
  const timer = setTimeout(() => {
    if (late !== undefined) waiters.set(requestID, late);
    waiter.reject(timedOut());
  }, timeoutMs);
  try {
    send();
    return await waiter.promise;
  } finally {
    clearTimeout(timer);
    if (waiters.get(requestID) === waiter) waiters.delete(requestID);
  }
}

function directError(error: unknown): DirectResult {
  return {
    error: error instanceof Error ? error.message : String(error),
    childRefusal: childRefusalOf(error),
  };
}

function isDirectFrame(frame: unknown): frame is SubagentTopicFrame {
  return (
    typeof frame === "object" &&
    frame !== null &&
    "data" in frame &&
    typeof frame.data === "string" &&
    "subject" in frame &&
    typeof frame.subject === "string" &&
    "streamID" in frame &&
    typeof frame.streamID === "string" &&
    "streamSeq" in frame &&
    isRequestID(frame.streamSeq)
  );
}

function isDirectRender(render: unknown): render is SubagentDirectRender {
  return (
    typeof render === "object" &&
    render !== null &&
    "skip" in render &&
    render.skip === false &&
    "content" in render &&
    typeof render.content === "string" &&
    !("delivery" in render && render.delivery !== undefined) &&
    (!("subagentIdentity" in render) ||
      HandledIdentitySchema.safeParse(render.subagentIdentity).success) &&
    (!("mayBeRepeat" in render) || typeof render.mayBeRepeat === "boolean") &&
    "envelope" in render &&
    typeof render.envelope === "object" &&
    render.envelope !== null &&
    "source" in render.envelope &&
    render.envelope.source === "agent" &&
    !("role" in render.envelope && render.envelope.role !== undefined)
  );
}

function openMainWorkerDirectLink(
  request: WorkerDirectRequest,
  owner: object,
  relay: SubagentTopicRelay,
  links: WorkerDirectLinks
): MainWorkerDirectLink {
  const { linkID, childID } = request;
  const channel = workerDirectChannel(linkID);
  const pending: DirectWaiters = new Map();
  let open = true;
  let nextDelivery = 0;
  channel.addEventListener("message", (event) => {
    acceptDirectResult(event.data, "direct-written", pending);
  });
  const target: SubagentTopicTarget = {
    topics: new Map(),
    open: () => open,
    async deliver({ data, subject, streamID, streamSeq }, render, writtenLate) {
      if (!open || render === undefined) {
        throw new Error("the worker reply link cannot take the frame");
      }
      const requestID = ++nextDelivery;
      const late = Promise.withResolvers<string>();
      const end = late.promise.then(writtenLate);
      end.catch(() => undefined);
      await waitForDirectResult(
        pending,
        requestID,
        () =>
          channel.postMessage({
            kind: "direct-deliver",
            requestID,
            frame: { data, subject, streamID, streamSeq },
            render,
          }),
        WORKER_DELIVERY_MS,
        () => new ChildRefusedError("at-work", end),
        late
      );
    },
  };
  const stop = () => {
    open = false;
    rejectDirectWaiters(pending, new ChildRefusedError("stopped-unanswered"));
  };
  const link: MainWorkerDirectLink = {
    owner,
    childID,
    channel,
    target,
    relay,
    stop,
    dispose: () => {
      stop();
      channel.close();
      if (links.get(linkID) === link) links.delete(linkID);
    },
  };
  try {
    relay.attachDirect(target, childID);
    links.set(linkID, link);
    return link;
  } catch (error) {
    link.dispose();
    throw error;
  }
}

async function handleWorkerDirectRequest(
  request: WorkerDirectRequest,
  links: WorkerDirectLinks
): Promise<void> {
  const { childID, kind, linkID, requestID } = request;
  const binding = links.get(linkID);
  let link = binding ?? undefined;
  if (link !== undefined && (link.childID !== childID || !link.target.open())) return;
  let result: DirectResult;
  try {
    if (binding === undefined && kind !== "direct-close") {
      const record = resolveOnMainThread(request.sessionFile ?? undefined, childID, true);
      if (record && record.topicRelay !== undefined) {
        link = openMainWorkerDirectLink(request, record.owner, record.topicRelay, links);
      }
    }
    if (kind === "direct-attach") return;
    if (kind === "direct-close" && link !== undefined) {
      link.stop();
      const dispose = setTimeout(link.dispose, WORKER_CLOSE_MS);
      try {
        await link.relay.detachDirect(link.target, childID);
      } finally {
        clearTimeout(dispose);
      }
    }
    const value =
      kind === "direct-address" ? await link?.relay.directAddress(link.target, childID) : "";
    result = { value: value ?? "" };
  } catch (error) {
    if (kind === "direct-attach") return;
    result = directError(error);
  }
  if (link !== undefined && links.get(linkID) !== link) return;
  if (kind === "direct-address" && link !== undefined && !link.target.open()) return;
  const channel = link?.channel ?? workerDirectChannel(linkID);
  try {
    channel.postMessage({ kind: "direct-result", requestID, ...result });
  } finally {
    if (link === undefined) {
      channel.close();
      if (kind === "direct-close" && binding === null) links.delete(linkID);
    } else if (kind === "direct-close") link.dispose();
  }
}

export function reattachWorkerDirectReplyTarget(childID: string, parentOwner: object): void {
  let latest: MainWorkerDirectLink | undefined;
  for (const link of store[MAIN_THREAD_RESOLVER]?.workerLinks.values() ?? []) {
    if (link?.owner === parentOwner && link.childID === childID && link.target.open())
      latest = link;
  }
  latest?.relay.attachDirect(latest.target, childID);
}

export function createWorkerDirectReplyLink(
  sessionFile: string | undefined,
  childID: string,
  target: SubagentTopicTarget
): WorkerDirectReplyLink | undefined {
  if (isMainThread) return undefined;
  const discovery = new BroadcastChannel(CHANNEL);
  discovery.unref();
  const linkID = crypto.randomUUID();
  const channel = workerDirectChannel(linkID);
  const pending: DirectWaiters = new Map();
  let nextRequest = 0;
  let latestDelivery = 0;
  const answering = new Set<Promise<void>>();
  let closing: Promise<void> | undefined;
  const receive = async (data: unknown): Promise<void> => {
    if (typeof data !== "object" || data === null || !("kind" in data)) return;
    if (data.kind !== "direct-deliver") {
      acceptDirectResult(data, "direct-result", pending);
      return;
    }
    if (!("requestID" in data) || !("frame" in data) || !("render" in data)) return;
    const { requestID, frame, render } = data;
    if (
      closing !== undefined ||
      !isRequestID(requestID) ||
      requestID <= latestDelivery ||
      !isDirectFrame(frame) ||
      !isDirectRender(render)
    ) {
      return;
    }
    latestDelivery = requestID;
    let result: DirectResult;
    try {
      if (!target.open()) throw new Error("the task subagent is closed");
      await target.deliver(frame, render);
      result = { value: "" };
    } catch (error) {
      result = directError(error);
    }
    channel.postMessage({ kind: "direct-written", requestID, ...result });
  };
  channel.addEventListener("message", (event) => {
    const answered = receive(event.data);
    answering.add(answered);
    void answered.finally(() => answering.delete(answered));
  });
  const request = (kind: WorkerDirectRequest["kind"]): WorkerDirectRequest => {
    return { kind, linkID, childID, sessionFile: sessionFile ?? null, requestID: ++nextRequest };
  };
  const ask = (kind: "direct-address" | "direct-close", timeoutMs: number) => {
    const message = request(kind);
    return waitForDirectResult(
      pending,
      message.requestID,
      () => discovery.postMessage(message),
      timeoutMs,
      () => new Error(`the main thread did not answer the worker's ${kind} request in time`)
    );
  };
  try {
    discovery.postMessage(request("direct-attach"));
  } catch (error) {
    discovery.close();
    channel.close();
    throw error;
  }
  return {
    address: () =>
      closing === undefined
        ? ask("direct-address", WORKER_ADDRESS_MS)
        : Promise.reject(new Error(LINK_CLOSED)),
    close: () =>
      (closing ??= (async () => {
        rejectDirectWaiters(pending, new Error(LINK_CLOSED));
        // The parent stops listening at the close, so each answer goes out before it.
        await Promise.allSettled(answering);
        try {
          await ask("direct-close", WORKER_CLOSE_MS);
        } finally {
          discovery.close();
          channel.close();
        }
      })()),
  };
}

function mainThreadResolver(hostRoster: () => Iterable<HostAgentRef>): MainThreadResolver {
  const existing = store[MAIN_THREAD_RESOLVER];
  if (existing !== undefined) {
    existing.hostRoster = hostRoster;
    return existing;
  }
  const channel = new BroadcastChannel(CHANNEL);
  channel.unref();
  const workerLinks: WorkerDirectLinks = new Map();
  channel.addEventListener("message", (event) => {
    const ask: unknown = event.data;
    if (isWorkerDirectRequest(ask)) {
      void handleWorkerDirectRequest(ask, workerLinks);
      return;
    }
    if (!isAsk(ask)) return;
    let answer: Answer;
    try {
      const record = resolveOnMainThread(ask.sessionFile ?? undefined, ask.sessionID);
      answer = { kind: "answer", id: ask.id, session: record ? record.sessionID : "" };
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      answer = { kind: "answer", id: ask.id, error: message };
    }
    channel.postMessage(answer);
  });
  const resolver: MainThreadResolver = { channel, hostRoster, workerLinks };
  store[MAIN_THREAD_RESOLVER] = resolver;
  return resolver;
}

export function recordEnvoySession(entry: {
  readonly previousKey: string | undefined;
  readonly sessionFile: string | undefined;
  readonly sessionID: string;
  readonly topicRelay?: SubagentTopicRelay;
  readonly hostRoster: () => Iterable<HostAgentRef>;
  readonly owner: object;
}): string | undefined {
  if (isMainThread) mainThreadResolver(entry.hostRoster);
  const sessions = recordedSessions();
  const { owners, heldIDs, heldKeys } = recordOwners();
  const key =
    entry.sessionFile ?? (entry.sessionID === "" ? undefined : `session:${entry.sessionID}`);
  if (
    entry.previousKey !== undefined &&
    entry.previousKey !== key &&
    owners.get(entry.previousKey) === entry.owner
  ) {
    sessions.delete(entry.previousKey);
    owners.delete(entry.previousKey);
  }
  if (key === undefined) {
    heldIDs.delete(entry.owner);
    heldKeys.delete(entry.owner);
    const links = store[MAIN_THREAD_RESOLVER]?.workerLinks;
    for (const [id, link] of links ?? []) {
      if (link?.owner !== entry.owner) continue;
      links?.set(id, null);
      link.dispose();
    }
    return undefined;
  }
  sessions.set(key, {
    sessionID: entry.sessionID,
    owner: entry.owner,
    topicRelay: entry.topicRelay,
  });
  owners.set(key, entry.owner);
  const held = heldIDs.get(entry.owner) ?? [];
  if (entry.sessionID !== "" && !held.includes(entry.sessionID)) {
    heldIDs.set(entry.owner, [...held, entry.sessionID]);
  }
  const keys = heldKeys.get(entry.owner) ?? [];
  if (!keys.includes(key)) heldKeys.set(entry.owner, [...keys, key]);
  return key;
}

export async function resolveEnvoySession(
  sessionFile: string | undefined,
  sessionID: string
): Promise<string> {
  if (isMainThread) {
    const record = resolveOnMainThread(sessionFile, sessionID);
    return record ? record.sessionID : "";
  }
  return askMainThread(sessionFile, sessionID);
}

export function resolveSubagentTopicRelay(
  sessionFile: string | undefined,
  sessionID: string
): SubagentTopicRelay | undefined {
  if (!isMainThread) return undefined;
  const record = resolveOnMainThread(sessionFile, sessionID, true);
  return record ? record.topicRelay : undefined;
}

function resolveOnMainThread(
  sessionFile: string | undefined,
  sessionID: string,
  useLiveParent = false
): EnvoySessionRecord | "" | undefined {
  const sessions = recordedSessions();
  const hostRoster = store[MAIN_THREAD_RESOLVER]?.hostRoster;
  const topLevel =
    hostRoster === undefined
      ? undefined
      : rosterTopLevel([...hostRoster()], sessionFile, sessionID, useLiveParent);
  if (topLevel !== undefined) return topLevel;
  for (let candidate = sessionFile; candidate !== undefined; ) {
    const directory = path.dirname(candidate);
    const parent = `${directory}.jsonl`;
    if (parent === candidate) break;
    const recorded = sessions.get(parent) ?? formerlyAt(parent);
    if (recorded !== undefined) return recorded;
    if (path.dirname(directory) === directory) break;
    candidate = parent;
  }
  return undefined;
}

function formerlyAt(key: string): EnvoySessionRecord | "" | undefined {
  const { owners, heldKeys } = recordOwners();
  const holders: EnvoySessionRecord[] = [];
  for (const [now, owner] of owners) {
    const recorded = recordedSessions().get(now);
    if (recorded !== undefined && heldKeys.get(owner)?.includes(key)) holders.push(recorded);
  }
  if (holders.length > 1) return "";
  return holders[0];
}

function rosterTopLevel(
  roster: readonly HostAgentRef[],
  sessionFile: string | undefined,
  sessionID: string,
  useLiveParent: boolean
): EnvoySessionRecord | "" | undefined {
  const own = roster.find(
    (ref) =>
      ref.kind !== "main" &&
      (ref.session === null
        ? sessionFile !== undefined && ref.sessionFile === sessionFile
        : sessionID !== "" && ref.session.sessionManager.getSessionId() === sessionID)
  );
  if (own === undefined) return undefined;
  const root = own.history?.rootSessionId;
  const liveParent =
    !root &&
    useLiveParent &&
    own.session !== null &&
    (own.parentId !== undefined || (own.ancestors?.length ?? 0) > 0);
  if (!root && !liveParent) return undefined;
  const sessions = recordedSessions();
  const { owners, heldIDs } = recordOwners();
  const holders: EnvoySessionRecord[] = [];
  for (const [key, owner] of owners) {
    const now = sessions.get(key);
    if (now !== undefined && root && heldIDs.get(owner)?.includes(root)) holders.push(now);
  }
  if (holders.length === 0 && !liveParent) return undefined;
  if (holders.length === 1) return holders[0];
  const byID = new Map(roster.map((ref) => [ref.id, ref]));
  const above = [...(own.ancestors ?? [])];
  if (above.length === 0) {
    for (let id = own.parentId; id !== undefined && !above.includes(id); ) {
      above.push(id);
      id = byID.get(id)?.parentId;
    }
  }
  const top = above.map((id) => byID.get(id)).find((ref) => ref?.kind === "main");
  const live = top?.session?.sessionManager.getSessionId();
  if (liveParent) {
    if (!live) return "";
    const record = sessions.get(top?.sessionFile ?? `session:${live}`);
    return record?.sessionID === live ? record : "";
  }
  return live === undefined ? "" : (holders.find((record) => record.sessionID === live) ?? "");
}

async function askMainThread(sessionFile: string | undefined, sessionID: string): Promise<string> {
  const channel = new BroadcastChannel(CHANNEL);
  const ask: Ask = {
    kind: "ask",
    id: crypto.randomUUID(),
    sessionFile: sessionFile ?? null,
    sessionID,
  };
  const answered = Promise.withResolvers<string>();
  const timer = setTimeout(() => answered.resolve(""), MAIN_THREAD_ANSWER_MS);
  channel.addEventListener("message", (event) => {
    const answer: unknown = event.data;
    if (!isAnswer(answer) || answer.id !== ask.id) return;
    if ("error" in answer) answered.reject(new Error(answer.error));
    else answered.resolve(answer.session);
  });
  try {
    channel.postMessage(ask);
    return await answered.promise;
  } finally {
    clearTimeout(timer);
    channel.close();
  }
}

export function resetEnvoySessionsForTests(): void {
  delete store[ENVOY_SESSIONS];
  delete store[RECORD_OWNERS];
  const resolver = store[MAIN_THREAD_RESOLVER];
  for (const link of resolver?.workerLinks.values() ?? []) link?.dispose();
  resolver?.channel.close();
  delete store[MAIN_THREAD_RESOLVER];
}
