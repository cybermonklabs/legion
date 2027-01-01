import { AsyncLocalStorage } from "node:async_hooks";
import { BUS_UNANSWERED_PREFIX } from "@legion/contracts";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { subjectsOverlap } from "@legion/envoy-client/stream-topics";
import { callOf } from "@legion/envoy-client/test/fake-dispatch";
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer";
import { leastAnswerFor } from "@legion/envoy-client/test/route-answers";
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer";
import {
  type ConnectionOptions,
  errors,
  type NatsConnection,
  type Status,
} from "@nats-io/nats-core";
import { connect as realConnect } from "@nats-io/transport-node";

type MessageHeaders = { readonly get: (name: string) => string };

type Subscription = {
  readonly unsubscribe: () => void;
  readonly [Symbol.asyncIterator]: () => AsyncIterator<{
    readonly subject: string;
    readonly data: Uint8Array;
    readonly reply: string;
    readonly headers?: MessageHeaders;
  }>;
};

export type SubscriptionControls = {
  readonly push: (data: string, reply?: string, headers?: Readonly<Record<string, string>>) => void;
  readonly end: () => void;
  readonly fail: (error: Error) => void;
  readonly active: () => boolean;
};

const openSubscriptions = new Map<string, SubscriptionControls>();

let relaySeq = 0;

const registeredTopics = new Set<string>();

function relayCarries(subject: string): boolean {
  for (const topic of registeredTopics) {
    if (subjectsOverlap(topic, subject)) return true;
  }
  return false;
}

let installedFetch: typeof globalThis.fetch = globalThis.fetch;
export const originalFetch: typeof globalThis.fetch = installedFetch;
export function standInFetch(
  answer: (...request: Parameters<typeof fetch>) => Promise<Response>
): typeof fetch {
  return Object.assign(answer, { preconnect: originalFetch.preconnect });
}
const keyedFetch = keyedLayer((input: string | URL | Request, init?: RequestInit) =>
  installedFetch(input, init)
);
const fetchDepth = new AsyncLocalStorage<number>();
const MOST_NESTED_FETCHES = 8;
const recordingFetch = (async (input, init) => {
  if (fromEndedRow()) {
    throw new Error("stopped fetch from an ended row");
  }
  const depth = (fetchDepth.getStore() ?? 0) + 1;
  if (depth > MOST_NESTED_FETCHES) {
    throw new Error(
      `a row's fetch handed its request on through globalThis.fetch ${MOST_NESTED_FETCHES} times: globalThis.fetch is this harness's recording wrapper, which calls the row's fetch again, so take the fetch to hand on to from rowFetch()`
    );
  }
  try {
    if (new URL(input.toString()).pathname === "/v1/interests/subscribe") {
      const body = JSON.parse(init?.body?.toString() ?? "{}") as {
        readonly topics?: readonly string[];
      };
      registeredTopics.clear();
      for (const topic of body.topics ?? []) registeredTopics.add(topic);
    }
  } catch {}
  return fetchDepth.run(depth, () => keyedFetch(input, init));
}) as typeof globalThis.fetch;
export const rowFetch = (): typeof globalThis.fetch => installedFetch;
Object.defineProperty(globalThis, "fetch", {
  configurable: true,
  get: () => recordingFetch,
  set: (next: typeof globalThis.fetch) => {
    if (fromEndedRow()) return;
    if (next !== recordingFetch) installedFetch = next;
  },
});

const rowBody = new AsyncLocalStorage<number>();

export let rowGeneration = 0;

export function advanceRowGeneration(): void {
  rowGeneration += 1;
}

export function rowCheck(): () => boolean {
  const generation = rowBody.getStore() ?? rowGeneration;
  return () => generation === rowGeneration;
}

export function stillOn(ownRow: () => boolean, what: string): void {
  if (!ownRow()) throw new Error(`stopped ${what}: the row ended`);
}

export function fromEndedRow(): boolean {
  return !rowCheck()();
}

export { rowBody as rowScope, rowGeneration as currentRow };

export function inRow(body: () => Promise<unknown>): () => Promise<unknown> {
  return () => rowBody.run(rowGeneration, body);
}

function relayControls(subject: string): SubscriptionControls | undefined {
  if (!relayCarries(subject)) return undefined;
  const AGENT_PREFIX = "notifications.agent.";
  let live: SubscriptionControls | undefined;
  let closed: SubscriptionControls | undefined;
  const own = subject.startsWith(AGENT_PREFIX)
    ? openSubscriptions.get(deliverSubject(subject.slice(AGENT_PREFIX.length)))
    : undefined;
  for (const [on, controls] of openSubscriptions) {
    if (!on.startsWith("notifications.envoy.deliver.")) continue;
    if (controls.active()) live ??= controls;
    else closed = controls;
  }
  const relay = own ?? live ?? closed;
  if (relay === undefined) return undefined;
  return {
    push: (data, reply, headers) => {
      relaySeq += 1;
      relay.push(data, reply === undefined || reply === "" ? `_INBOX.relay.${relaySeq}` : reply, {
        [RelayHeader.subject]: subject,
        [RelayHeader.streamSeq]: String(relaySeq),
        [RelayHeader.streamID]: TEST_STREAM_ID,
        [RelayHeader.delivered]: "1",
        [RelayHeader.storedAt]: new Date().toISOString(),
        ...headers,
      });
    },
    end: relay.end,
    fail: relay.fail,
    active: relay.active,
  };
}

export const natsState = {
  subscriptions: new Map<string, Subscription>(),
  controls: {
    get: (subject: string): SubscriptionControls | undefined =>
      openSubscriptions.get(subject) ?? relayControls(subject),
    has: (subject: string): boolean => openSubscriptions.has(subject) || relayCarries(subject),
    set: (subject: string, controls: SubscriptionControls): void => {
      openSubscriptions.set(subject, controls);
    },
    clear: (): void => openSubscriptions.clear(),
    keys: (): IterableIterator<string> => openSubscriptions.keys(),
    open: (): string[] =>
      [...openSubscriptions]
        .filter(([, controls]) => controls.active())
        .map(([subject]) => subject)
        .sort(),
  },
  controlsByTopic: new Map<string, SubscriptionControls[]>(),
  published: [] as { readonly subject: string; readonly data: Uint8Array | undefined }[],
  onPublish: undefined as ((subject: string) => void) | undefined,
  failSubscribes: 0,
  connectedNames: [] as string[],
  connects: [] as { readonly servers: readonly string[]; readonly authenticated: boolean }[],
  presented: [] as string[],
  timeline: [] as string[],
  closedNames: [] as string[],
  connections: [] as {
    readonly close: () => Promise<void>;
    readonly reconnect: () => Promise<void>;
  }[],
  failConnects: 0,
  failError: (): unknown => new errors.ConnectionError("connection refused"),
  closeError: undefined as Error | undefined,
  connectionsClosed: false,
  realConnect: false,
  heldConnect: undefined as Promise<void> | undefined,
  drainHangs: false,
  drainStarted: false,
  statusReaders: [] as ((status: Status) => void)[],
  flushes: [] as string[][],
  heldFlush: undefined as Promise<void> | undefined,
  failFlushOnSubject: undefined as string | undefined,
  failFlushClosesConnection: false,
};

export function pushNatsStatus(type: "reconnect" | "disconnect"): void {
  if (fromEndedRow()) return;
  for (const read of natsState.statusReaders) read({ type, server: "stand-in" });
}

export const natsStandInConnect = async (options: {
  readonly name: string;
  readonly servers: readonly string[];
  readonly authenticator?: unknown;
}) => {
  const { name, servers, authenticator } = options;
  const sameRow = rowCheck();
  const connectWith = (nonce: string) => {
    if (typeof authenticator !== "function") return;
    const credential = (authenticator as (nonce: string) => unknown)(nonce);
    if (typeof credential === "object" && credential !== null && "auth_token" in credential) {
      natsState.presented.push(String(credential.auth_token));
    }
  };
  let late = !sameRow();
  if (!late) {
    if (natsState.failConnects > 0) {
      natsState.failConnects -= 1;
      const failure = natsState.failError();
      if (failure instanceof errors.AuthorizationError) connectWith("stand-in-nonce");
      throw failure;
    }
    natsState.connectedNames.push(name);
    natsState.connects.push({ servers, authenticated: authenticator !== undefined });
    connectWith("stand-in-nonce");
    if (natsState.heldConnect !== undefined) {
      await natsState.heldConnect;
      late = !sameRow();
    }
    if (!late && natsState.realConnect) {
      return realConnect(options as unknown as Parameters<typeof realConnect>[0]);
    }
  }
  let closed = false;
  const ended = Promise.withResolvers<Error | undefined>();
  const made = {
    isClosed: () => closed || natsState.connectionsClosed,
    closed: () => ended.promise,
    close: async () => {
      closed = true;
      if (!sameRow()) {
        ended.resolve(undefined);
        return;
      }
      natsState.closedNames.push(name);
      ended.resolve(natsState.closeError);
    },
    drain: async () => {
      if (!sameRow()) return;
      natsState.drainStarted = true;
      if (natsState.drainHangs) await Promise.withResolvers<never>().promise;
    },
    reconnect: async () => {
      if (!sameRow()) return;
      natsState.timeline.push("reconnect");
      connectWith("stand-in-nonce-again");
      setTimeout(() => {
        if (sameRow()) pushNatsStatus("reconnect");
      }, 0);
    },
    status: () => {
      const queued: Status[] = [];
      let wake: (() => void) | undefined;
      const reader = (status: Status) => {
        queued.push(status);
        wake?.();
        wake = undefined;
      };
      if (sameRow()) natsState.statusReaders.push(reader);
      return {
        [Symbol.asyncIterator]: () => ({
          next: async (): Promise<IteratorResult<Status>> => {
            for (;;) {
              if (closed) return { done: true, value: undefined };
              const status = queued.shift();
              if (status !== undefined) return { done: false, value: status };
              const pending = Promise.withResolvers<void>();
              wake = pending.resolve;
              await pending.promise;
            }
          },
        }),
      };
    },
    flush: async () => {
      if (!sameRow()) return;
      natsState.flushes.push([...natsState.subscriptions.keys()]);
      if (natsState.heldFlush !== undefined) {
        await natsState.heldFlush;
        if (!sameRow()) return;
      }
      const failing = natsState.failFlushOnSubject;
      if (failing !== undefined && natsState.controls.has(failing)) {
        natsState.failFlushOnSubject = undefined;
        if (natsState.failFlushClosesConnection) closed = true;
        throw new Error(`FLUSH_FAILED ${failing}`);
      }
    },
    stats: () => ({ inBytes: 0, outBytes: 0, inMsgs: 0, outMsgs: natsState.published.length }),
    publish: (subject: string, data?: Uint8Array) => {
      if (!sameRow()) return;
      natsState.published.push({ subject, data });
      natsState.onPublish?.(subject);
    },
    subscribe: (topic: string) => {
      if (!sameRow()) return endedRowSubscription();
      natsState.timeline.push(`subscribe ${topic}`);
      if (natsState.failSubscribes > 0) {
        natsState.failSubscribes -= 1;
        throw new Error("SUBSCRIBE_FAILED");
      }
      let active = true;
      const queue: {
        readonly subject: string;
        readonly data: Uint8Array;
        readonly reply: string;
        readonly headers?: MessageHeaders;
      }[] = [];
      let wake: (() => void) | undefined;
      let ended = false;
      let failure: Error | undefined;
      const notify = () => {
        wake?.();
        wake = undefined;
      };
      const controls = {
        push: (data: string, reply = "", headers?: Readonly<Record<string, string>>) => {
          queue.push({
            subject: topic,
            data: new TextEncoder().encode(data),
            reply,
            ...(headers === undefined
              ? {}
              : { headers: { get: (name: string) => headers[name] ?? "" } }),
          });
          notify();
        },
        end: () => {
          ended = true;
          notify();
        },
        fail: (error: Error) => {
          failure = error;
          notify();
        },
        active: () => active,
      };
      natsState.controls.set(topic, controls);
      const controlsForTopic = natsState.controlsByTopic.get(topic);
      if (controlsForTopic === undefined) natsState.controlsByTopic.set(topic, [controls]);
      else controlsForTopic.push(controls);
      const subscription: Subscription = {
        unsubscribe: () => {
          active = false;
          notify();
        },
        [Symbol.asyncIterator]: () => ({
          next: async (): Promise<
            IteratorResult<{
              readonly subject: string;
              readonly data: Uint8Array;
              readonly reply: string;
              readonly headers?: MessageHeaders;
            }>
          > => {
            for (;;) {
              if (failure) throw failure;
              if (!active || ended) return { done: true, value: undefined };
              const item = queue.shift();
              if (item) return { done: false, value: item };
              const pending = Promise.withResolvers<void>();
              wake = pending.resolve;
              await pending.promise;
            }
          },
        }),
      };
      natsState.subscriptions.set(topic, subscription);
      return subscription;
    },
  };
  if (!late) natsState.connections.push(made);
  return made;
};

export const natsStandIn = (options?: ConnectionOptions): Promise<NatsConnection> =>
  natsStandInConnect(
    options as Parameters<typeof natsStandInConnect>[0]
  ) as unknown as Promise<NatsConnection>;

function endedRowSubscription(): Subscription {
  const unsubscribed = Promise.withResolvers<void>();
  return {
    unsubscribe: () => unsubscribed.resolve(),
    [Symbol.asyncIterator]: () => ({
      next: async () => {
        await unsubscribed.promise;
        return { done: true, value: undefined };
      },
    }),
  };
}

export const TEST_STREAM_ID = "stream-test";

export function response(body: unknown): Response {
  return new Response(JSON.stringify(body), {
    headers: { "Content-Type": "application/json" },
    status: 200,
  });
}

export function noCheckIns(url: URL): Response | undefined {
  return url.pathname === "/api/v2/issues" &&
    url.searchParams.has("check_in") &&
    url.searchParams.getAll("include").includes("check_in")
    ? response({ items: [], total: 0, limit: 250, offset: 0, next: null })
    : undefined;
}

export function busOutageAnswer(status: number): Response {
  return Response.json(
    { error: `${BUS_UNANSWERED_PREFIX}: bus: NATS is reconnecting` },
    { status }
  );
}

export function heldUntilAborted(
  release: Promise<unknown>,
  signal: AbortSignal | null | undefined
): Promise<unknown> {
  return new Promise((resolve, reject) => {
    signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
    release.then(resolve, reject);
  });
}

export function responseWithRegistration(
  input: string | URL | Request,
  init: RequestInit | undefined,
  fallback: unknown
): Response {
  const { url, method } = callOf(input, init);
  const path = url.pathname;
  const written =
    (method === "POST" || method === "PATCH") && /^\/api\/v[12]\//.test(path)
      ? leastAnswerFor(method, path)
      : undefined;
  if (written !== undefined) {
    return new Response(JSON.stringify(written.body), {
      headers: { "Content-Type": "application/json" },
      status: written.status,
    });
  }
  if (path !== "/v1/interests/subscribe") return noCheckIns(url) ?? response(fallback);
  const body = JSON.parse(init?.body?.toString() ?? "{}") as {
    readonly session_id: string;
    readonly dir: string;
    readonly topics: readonly string[];
  };
  return response({
    session_id: body.session_id,
    machine_id: "test",
    dir: body.dir,
    topics: body.topics,
    delivery: consumerDelivery(body.session_id, { streamID: TEST_STREAM_ID }),
  });
}

export function claimGranted(session: string, role: string): Response {
  return response({
    session_id: session,
    machine_id: "test",
    dir: "/tmp/envoy-omp-test",
    topics: [`notifications.role.${role}`],
  });
}

export function resetNatsStandIn(): void {
  natsState.connectedNames.length = 0;
  natsState.connects.length = 0;
  natsState.presented.length = 0;
  natsState.timeline.length = 0;
  natsState.closedNames.length = 0;
  natsState.connections.length = 0;
  natsState.heldConnect = undefined;
  natsState.published.length = 0;
  natsState.onPublish = undefined;
  natsState.subscriptions.clear();
  natsState.controls.clear();
  registeredTopics.clear();
  relaySeq = 0;
  natsState.controlsByTopic.clear();
  natsState.failConnects = 0;
  natsState.failError = () => new errors.ConnectionError("connection refused");
  natsState.closeError = undefined;
  natsState.connectionsClosed = false;
  natsState.failSubscribes = 0;
  natsState.realConnect = false;
  natsState.drainHangs = false;
  natsState.drainStarted = false;
  natsState.statusReaders.length = 0;
  natsState.heldFlush = undefined;
  natsState.flushes.length = 0;
  natsState.failFlushOnSubject = undefined;
  natsState.failFlushClosesConnection = false;
}
