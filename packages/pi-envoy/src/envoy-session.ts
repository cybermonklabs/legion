import path from "node:path";
import { isMainThread } from "node:worker_threads";
import type { ConsumerFrame } from "@legion/envoy-client/consumer-delivery";
import type { RenderInboundResult } from "@legion/envoy-client/delivery";
import type { SubscribeResult } from "@legion/envoy-client/transport";

type SubagentTopicFrame = Pick<ConsumerFrame, "data" | "subject" | "streamID" | "streamSeq">;

export interface SubagentTopicTarget {
  readonly topics: Map<string, number>;
  readonly open: () => boolean;
  readonly deliver: (
    frame: SubagentTopicFrame,
    direct?: RenderInboundResult
  ) => void | Promise<void>;
}

export interface SubagentTopicRelay {
  subscribe(
    target: SubagentTopicTarget,
    topics: readonly string[]
  ): Promise<{
    readonly answer: SubscribeResult;
    readonly added: string[];
    readonly already: string[];
    readonly refused: string[];
  }>;
  directAddress(target: SubagentTopicTarget, childID: string): Promise<string | undefined>;
  attachDirect(target: SubagentTopicTarget, childID: string): void;
  detachDirect(target: SubagentTopicTarget, childID: string): Promise<void>;
  unsubscribe(target: SubagentTopicTarget, topics: readonly string[]): Promise<string[]>;
}

interface EnvoySessionRecord {
  readonly sessionID: string;
  readonly owner: object;
  readonly topicRelay?: SubagentTopicRelay;
}

/**
 * A task subagent borrows the top-level session's relay. Extension instances have separate
 * closures even when they share a process, so the owning relay is recorded here once.
 *
 * It is a map, not one slot: an ACP host runs several top-level sessions in one process, each
 * `kind: "main"`, and a single slot would hand a subagent whichever of them last started or
 * switched. The key is OMP's own subagent layout — a subagent's transcript sits inside a
 * directory named after its parent's transcript file minus `.jsonl`, the same layout the subagent
 * check's transcript fallback reads (`transcriptSaysSubagent` in
 * `@legion/pi-shared/subagent-session`) — so a subagent the host's roster does not place resolves
 * its own parent by walking that layout up (`resolveOnMainThread`).
 *
 * Every top-level session runs on the main thread, so the record is the main thread's. Oh My Pi
 * can run a `task` subagent on a worker thread (`thread/subagent-worker.ts`), whose `globalThis`
 * is a different one: a subagent there asks the main thread, which answers from this record
 * (`resolveEnvoySession`).
 */
const ENVOY_SESSIONS = Symbol.for("legion.pi-envoy.envoy-session");

/**
 * Who wrote each recorded entry, and every id and key each writer has held in this process.
 *
 * `owners` maps a record key to the extension instance that wrote it, so a switch deletes only
 * its own entry. `heldIDs` and `heldKeys` map each writer to the ids and the keys it has held: a
 * `/fork`, `/new`, a resume or the drift heal moves the instance to another, and a subagent
 * spawned under an earlier one still belongs to it (`rosterTopLevel`, `formerlyAt`).
 */
const RECORD_OWNERS = Symbol.for("legion.pi-envoy.envoy-session.record-owners");

interface RecordOwners {
  readonly owners: Map<string, object>;
  readonly heldIDs: Map<object, readonly string[]>;
  readonly heldKeys: Map<object, readonly string[]>;
}

/** What the main thread resolves with beside the record (`mainThreadResolver`). */
const MAIN_THREAD_RESOLVER = Symbol.for("legion.pi-envoy.envoy-session.main-thread");

/**
 * The channel a worker thread's subagent asks the main thread on. A `BroadcastChannel` reaches
 * each other channel of that name in this process, on any thread, and nothing outside it.
 */
const CHANNEL = "legion.pi-envoy.envoy-session";

function dbg(...parts: unknown[]): void {
  console.error(`[dbg ${isMainThread ? "main" : "worker"} ${performance.now().toFixed(1)}]`, ...parts);
}

/**
 * How long a worker thread's subagent waits for the main thread's answer. The main thread answers
 * between its other work, far sooner than this. With no answer by then, the main thread is
 * stalled or keeps no record (no top-level instance of this module ever started there), and the
 * subagent reports no reply address: its send goes out as no session, as one with no parent does.
 */
const MAIN_THREAD_ANSWER_MS = 2_000;

/**
 * An agent of the host's roster (`AgentRegistry.list()`), as far as the lineage read here uses
 * it: `history.rootSessionId` is the id of the main session whose tree a subagent joined, recorded
 * at its spawn or restore; a `"main"` one is a top-level session, which `ancestors` (nearest
 * first) or else `parentId` lead to from a subagent; and `session` is null once the agent is
 * parked or aborted.
 */
export interface HostAgentRef {
  readonly id: string;
  readonly kind: string;
  readonly parentId?: string;
  readonly ancestors?: readonly string[];
  readonly history?: { readonly rootSessionId?: string };
  readonly session: { readonly sessionManager: { getSessionId(): string } } | null;
  readonly sessionFile: string | null;
}

/**
 * What the main thread resolves a subagent with beside its record: the host's roster, read
 * through the reader the latest record came with, and the channel it answers worker threads on.
 */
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

/** A worker thread's question: the session a reply to this subagent reaches. */
interface Ask {
  readonly kind: "ask";
  readonly id: string;
  readonly sessionFile: string | null;
  readonly sessionID: string;
}

/** The main thread's answer to the ask `id`: the session, or the error its resolution threw. */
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

// A null link has already had an owner. It cannot discover a new one before the worker closes.
type WorkerDirectLinks = Map<string, MainWorkerDirectLink | null>;

type DirectResult = { readonly value: string } | { readonly error: string };
type DirectWaiters = Map<number, PromiseWithResolvers<string>>;

const WORKER_ADDRESS_MS = 10_000;
const WORKER_DELIVERY_MS = 5_000;
// Oh My Pi gives extension shutdown handlers two seconds.
const WORKER_CLOSE_MS = 1_000;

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
  // Only discovery goes on the shared channel. No other subagent's link receives these cards.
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
  if (typeof error === "string") waiter.reject(new Error(error));
  else if (typeof value === "string") waiter.resolve(value);
}

function rejectDirectWaiters(waiters: DirectWaiters): void {
  for (const waiter of waiters.values()) waiter.reject(new Error("the worker reply link closed"));
  waiters.clear();
}

async function waitForDirectResult(
  waiters: DirectWaiters,
  requestID: number,
  send: () => void,
  timeoutMs: number,
  timeoutMessage: string
): Promise<string> {
  const waiter = Promise.withResolvers<string>();
  waiters.set(requestID, waiter);
  const timer = setTimeout(() => {
    dbg("timer fired", requestID, timeoutMessage);
    waiters.delete(requestID);
    waiter.reject(new Error(timeoutMessage));
  }, timeoutMs);
  try {
    send();
    return await waiter.promise;
  } finally {
    clearTimeout(timer);
    waiters.delete(requestID);
  }
}

function directError(error: unknown): DirectResult {
  return { error: error instanceof Error ? error.message : String(error) };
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

function isDirectRender(render: unknown): render is RenderInboundResult {
  return (
    typeof render === "object" &&
    render !== null &&
    "skip" in render &&
    render.skip === false &&
    "content" in render &&
    typeof render.content === "string" &&
    !("delivery" in render && render.delivery !== undefined) &&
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
    async deliver({ data, subject, streamID, streamSeq }, render) {
      if (!open || render === undefined) {
        throw new Error("the worker reply link cannot take the frame");
      }
      const requestID = ++nextDelivery;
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
        "the worker did not write its direct Envoy message in time"
      );
    },
  };
  const stop = () => {
    open = false;
    rejectDirectWaiters(pending);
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
  dbg("main got", kind, requestID, linkID.slice(0, 8), links.has(linkID) ? (links.get(linkID) === null ? "null" : "link") : "none");
  const binding = links.get(linkID);
  let link = binding ?? undefined;
  if (link !== undefined && (link.childID !== childID || !link.target.open())) {
    dbg("main early return: child or closed", requestID);
    return;
  }
  let result: DirectResult;
  try {
    // A resumed worker gets a fresh link and attaches to any alias the parent kept for it.
    // Resolve again on address if the owner was not yet recorded at worker startup.
    if (binding === undefined && kind !== "direct-close") {
      const record = resolveOnMainThread(request.sessionFile ?? undefined, childID, true);
      if (record && record.topicRelay !== undefined) {
        link = openMainWorkerDirectLink(request, record.owner, record.topicRelay, links);
      }
    }
    if (kind === "direct-attach") return;
    if (kind === "direct-close" && link !== undefined) {
      link.stop();
      // A stuck relay teardown must not retain a channel or a closed target.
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
  // Closing can race a registration. Never post its answer through a disposed channel.
  if (link !== undefined && links.get(linkID) !== link) {
    dbg("main early return: link replaced", requestID);
    return;
  }
  if (kind === "direct-address" && link !== undefined && !link.target.open()) {
    dbg("main early return: target closed", requestID);
    return;
  }
  const channel = link?.channel ?? workerDirectChannel(linkID);
  try {
    dbg("main posts direct-result", requestID, JSON.stringify(result));
    channel.postMessage({ kind: "direct-result", requestID, ...result });
  } finally {
    if (link === undefined) {
      channel.close();
      if (kind === "direct-close" && binding === null) links.delete(linkID);
    } else if (kind === "direct-close") link.dispose();
  }
}

/** Restore an early startup attachment the host cleared while that same child was still parked. */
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
    if (closing === undefined) {
      channel.postMessage({ kind: "direct-written", requestID, ...result });
    }
  };
  channel.addEventListener("message", (event) => {
    dbg("worker link got", JSON.stringify(event.data).slice(0, 120));
    void receive(event.data);
  });
  const request = (kind: WorkerDirectRequest["kind"]): WorkerDirectRequest => {
    return { kind, linkID, childID, sessionFile: sessionFile ?? null, requestID: ++nextRequest };
  };
  const ask = (kind: "direct-address" | "direct-close", timeoutMs: number) => {
    const message = request(kind);
    dbg("worker asks", kind, message.requestID, linkID.slice(0, 8));
    return waitForDirectResult(
      pending,
      message.requestID,
      () => discovery.postMessage(message),
      timeoutMs,
      `the main thread did not answer the worker's ${kind} request in time`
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
        : Promise.reject(new Error("the worker reply link closed")),
    close: () =>
      (closing ??= (async () => {
        dbg("worker closing link", linkID.slice(0, 8));
        rejectDirectWaiters(pending);
        try {
          await ask("direct-close", WORKER_CLOSE_MS);
        } finally {
          discovery.close();
          channel.close();
          dbg("worker closed link channels", linkID.slice(0, 8));
        }
      })()),
  };
}

/**
 * The main thread's resolver, started by the first record on the main thread and given the
 * roster reader of each record after it. From its start the main thread answers each worker
 * thread's ask from its record. The channel is unreferenced: it answers while the process runs,
 * and keeps no process running that has nothing else to do.
 */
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
    // Thrown here, an error would be uncaught on the host's main thread, which ends the process.
    // It goes to the asking worker instead, whose resolution then fails as the main thread's
    // own would.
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

/**
 * Publish this top-level session, replacing whatever this instance recorded before.
 *
 * Returns the key written, which the caller hands back as `previousKey` next time: a session
 * whose id or transcript path changes (`/fork`, `/handoff`, `/new`, a resume) must leave no
 * entry behind under its old key, or a later subagent walking that path up would be handed an
 * id its parent has retired. The same call with no transcript and no id — what
 * `session_shutdown` makes — deletes the entry and records nothing, so a subagent that outlives
 * its parent names no dead session.
 *
 * A session whose host has not minted its id yet is still recorded, under its transcript path,
 * with the empty id it has: its subagents must resolve *it* and report no address until the
 * heartbeat's drift heal fills the id in, rather than fall through to another live session.
 *
 * `owner` is the writing extension instance. It deletes its previous entry only while that entry
 * is still its own: an ACP host can release a transcript on a switch, and another top-level
 * session can resume and record it before the first one's switch publishes. Every id the owner
 * records is kept for it (`RECORD_OWNERS`) until its shutdown call.
 *
 * `hostRoster` reads the host's roster of agents, where resolution first finds a subagent's
 * top-level session, before its transcript path is read (`resolveOnMainThread`). The first
 * record on the main thread starts its answers to worker threads (`mainThreadResolver`). A record
 * on a worker thread starts none: a subagent's instance makes the shutdown call there too, and a
 * worker that answered from its own record, which is always empty, would race the main thread's
 * answer.
 */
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
  // A transcript path is absolute, so the id-based key of a session with no transcript on disk
  // (SQL storage, `--no-session`) can never be mistaken for one a walk-up would produce. With
  // neither a transcript nor an id there is nothing to key on, and nothing to record.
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

/**
 * The top-level session that spawned the subagent whose transcript is `sessionFile` and whose
 * host session id is `sessionID`, or `""` when this process cannot say.
 *
 * On the main thread, from its record (`resolveOnMainThread`). On a worker thread, whose
 * `globalThis` holds no record, by asking the main thread for the same answer
 * (`askMainThread`).
 */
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

/**
 * `resolveEnvoySession` on the main thread, over its record.
 *
 * The host's own record of the subagent decides first (`rosterTopLevel`): its roster entry names
 * the main session whose tree the subagent joined, by that session's id at the spawn or restore
 * (`history.rootSessionId`). The recorded top-level session that has held that id in this process
 * is the answer, under the id it holds now, so a subagent follows its parent through `/fork`,
 * `/new`, a resume and a `/move`, and never takes a session that registered under the parent's
 * roster id since, nor, while its parent runs, one that resumed a transcript the parent forked
 * away from. A session Envoy no longer records takes no reply, since Envoy deletes its record when
 * its shutdown begins.
 *
 * Where the host's record cannot say (a host without the registry export, a subagent the global
 * roster does not list or lists with no root, or a root no recorded session has held), the
 * transcript path decides. The walk is OMP's layout: `<parent>.jsonl` sits beside the directory
 * holding `<parent>/`'s subagent transcripts, and a subagent of a subagent nests one level deeper,
 * so each step takes the transcript's directory and appends `.jsonl` until a recorded session
 * matches: the one recorded under it now, else the one recorded under it before a switch
 * (`formerlyAt`), under the id it holds now. Nothing else is an answer: a subagent that names a
 * live session that never spawned it sends its peers to the wrong session, which is worse than a
 * subagent that admits it has no reply address.
 */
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
    // The filesystem root is its own parent; stop rather than walking it forever.
    if (path.dirname(directory) === directory) break;
    candidate = parent;
  }
  return undefined;
}

/**
 * The session that was recorded under `key` before a switch, if one was:
 * a subagent spawned there still belongs to it, as when a session that `--restore` resumed
 * from a subagent's transcript forks, and the host has recorded its restored subagents' root as
 * the tree that transcript came from. When two sessions have been recorded under it (one forked
 * away and another resumed it and moved on too), nothing says which spawned the subagent, and the
 * answer is `""`.
 */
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

/**
 * The recorded top-level session that has held the subagent's root id, `""` when
 * two have held it and the roster does not say which spawned the subagent, and `undefined` when
 * the host's record cannot say: the roster lists no such subagent, or no root for it, or no
 * recorded session has held that root.
 *
 * The subagent's own entry is found as the subagent check finds it (`registeredSubagent` in
 * `@legion/pi-shared/subagent-session`): a live one by its live id, a parked one by its
 * transcript. Two sessions hold one id when one forked away from a transcript and the other
 * resumed it; then the roster's top-level entry above the subagent, the first `"main"` one among
 * its `ancestors` (else along its `parentId`s), says which, by its live id.
 */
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
  // A live roster link can select the relay even when the host has no saved root id.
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

/**
 * `resolveEnvoySession` on a worker thread: the main thread's answer, or `""` when none comes
 * within `MAIN_THREAD_ANSWER_MS`, and the main thread's error, thrown here, when its resolution
 * threw one. Each ask carries an id of its own, since every worker thread asking at the same time
 * hears every answer.
 */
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

// The record and the main thread's resolver outlive every extension instance in the process; a
// suite that boots several sessions in one process clears both between tests. Production callers
// never call this.
export function resetEnvoySessionsForTests(): void {
  delete store[ENVOY_SESSIONS];
  delete store[RECORD_OWNERS];
  const resolver = store[MAIN_THREAD_RESOLVER];
  for (const link of resolver?.workerLinks.values() ?? []) link?.dispose();
  resolver?.channel.close();
  delete store[MAIN_THREAD_RESOLVER];
}
