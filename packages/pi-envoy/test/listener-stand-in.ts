import { AsyncLocalStorage } from "node:async_hooks";
import { randomUUID } from "node:crypto";
import {
  agentStreamControlSubject,
  BUS_UNANSWERED_PREFIX,
  legacyAgentSubject,
} from "@legion/contracts";
import type { HostWord } from "@legion/envoy-client/host/session-transport";
import { subjectsOverlap } from "@legion/envoy-client/stream-topics";
import { callOf } from "@legion/envoy-client/test/fake-dispatch";
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer";
import { leastAnswerFor } from "@legion/envoy-client/test/route-answers";
import type { StandInLibrary } from "@legion/envoy-client/test/stand-in-library";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import {
  type ConnectionOptions,
  errors,
  type NatsConnection,
  type Status,
} from "@nats-io/nats-core";
import { connect as realConnect } from "@nats-io/transport-node";
import { RoleStore } from "./role-store";
import { fromEndedRow, rowCheck } from "./row-scope";
import type { PublishingLibrary } from "./stand-in-envoy";

export * from "./row-scope";

export type SubscriptionControls = {
  readonly push: (data: string, reply?: string, firstAt?: number) => void;
  readonly active: () => boolean;
};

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

export function publish(subject: string, data: Uint8Array): void {
  natsState.published.push({ subject, data });
  natsState.onPublish?.(subject);
}

export const settlementOf = (word: HostWord): "done" | "nak" =>
  word === "handled" || word === "handled-before" ? "done" : "nak";

function carries(library: StandInLibrary, subject: string): boolean {
  const { session } = library.options;
  if ([legacyAgentSubject(session), agentStreamControlSubject(session)].includes(subject)) {
    return true;
  }
  return [...library.followed()].some((topic) => subjectsOverlap(topic, subject));
}

function giveMail(
  library: StandInLibrary,
  subject: string,
  data: string,
  reply: string,
  firstAt: number
): void {
  const mail = { origin_subject: subject, first_at: firstAt };
  void library.give(randomUUID(), data, { mail }).then((word) => {
    if (reply !== "") publish(reply, new TextEncoder().encode(settlementOf(word)));
  });
}

function mailboxOf(session: string) {
  const library = natsState.libraries.findLast(
    (each) => !each.isClosed && each.options.session === session
  );
  if (library === undefined) throw new Error(`session ${session} has no open mail`);
  return {
    push: (subject: string, data: string, reply = ""): void =>
      giveMail(library, subject, data, reply, Date.now()),
  };
}

function libraryControls(subject: string): SubscriptionControls | undefined {
  const library = natsState.libraries.findLast((each) => !each.isClosed && carries(each, subject));
  if (library === undefined) return undefined;
  return {
    push: (data, reply = "", firstAt = Date.now()) => {
      if (subject === agentStreamControlSubject(library.options.session)) {
        const answer = (body: Uint8Array): boolean => {
          if (!library.isClosed && library.isConnected) publish(reply, body);
          return !library.isClosed && library.isConnected;
        };
        library.takeOrder(new TextEncoder().encode(data), reply === "" ? undefined : answer);
        return;
      }
      giveMail(library, subject, data, reply, firstAt);
    },
    active: () => !library.isClosed,
  };
}

export const natsState = {
  libraries: [] as PublishingLibrary[],
  roles: new RoleStore(),
  controls: {
    get: libraryControls,
    has: (subject: string): boolean => libraryControls(subject) !== undefined,
  },
  mailbox: mailboxOf,
  published: [] as { readonly subject: string; readonly data: Uint8Array | undefined }[],
  onPublish: undefined as ((subject: string) => void) | undefined,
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
  statusReaders: [] as ((status: Status) => void)[],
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
  };
  if (!late) natsState.connections.push(made);
  return made;
};

export const natsStandIn = (options?: ConnectionOptions): Promise<NatsConnection> =>
  natsStandInConnect(
    options as Parameters<typeof natsStandInConnect>[0]
  ) as unknown as Promise<NatsConnection>;

export function response(body: unknown): Response {
  return new Response(JSON.stringify(body), {
    headers: { "Content-Type": "application/json" },
    status: 200,
  });
}

const SESSION_CHECK_INS = /^\/api\/v2\/agents\/[^/]+\/check-ins$/;

export function noCheckIns(url: URL): Response | undefined {
  if (url.pathname === "/api/v2/issues" && url.searchParams.has("check_in")) {
    return response({
      items: [],
      total: 0,
      limit: Number(url.searchParams.get("limit")),
      offset: Number(url.searchParams.get("offset")),
    });
  }
  return SESSION_CHECK_INS.test(url.pathname)
    ? response({ now: new Date().toISOString(), check_ins: [] })
    : undefined;
}

export function brokerTrade(url: URL): Response | undefined {
  if (url.pathname !== "/v1/oauth/token") return undefined;
  return Response.json({
    access_token: fixtureSecret("broker"),
    expires_in: 600,
    issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
    token_type: "DPoP",
  });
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
  return noCheckIns(url) ?? brokerTrade(url) ?? natsState.roles.lookup(url) ?? response(fallback);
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
  natsState.libraries.length = 0;
  natsState.roles = new RoleStore();
  natsState.failConnects = 0;
  natsState.failError = () => new errors.ConnectionError("connection refused");
  natsState.closeError = undefined;
  natsState.connectionsClosed = false;
  natsState.realConnect = false;
  natsState.statusReaders.length = 0;
}
