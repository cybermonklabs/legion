import { lazySchema } from "@legion/contracts/lazy-schema";
import { messageFor } from "@legion/envoy-client/errors";
import { z } from "zod";

/** Names the socket of Envoy's program. The launcher sets it for the agent. */
export const PROGRAM_SOCKET_VAR = "ENVOY_AGENT_SOCKET";

/** The socket is away for a moment when the program starts again: ten seconds of tries. */
const TRY_AGAIN_MS = 250;
const TRIES = 40;
const INBOX_MOST = 50;

const Topics = /* @__PURE__ */ lazySchema("Topics", () => z.array(z.string()));
const Subscribed = /* @__PURE__ */ lazySchema("Subscribed", () =>
  z.object({
    added: Topics,
    already: Topics,
    refused: z.array(z.object({ topic: z.string(), reason: z.string() })),
    warnings: z.array(z.string()),
    registration_error: z.string().optional(),
  })
);
const Unsubscribed = /* @__PURE__ */ lazySchema("Unsubscribed", () =>
  z.object({ removed: Topics, kept: Topics, registration_error: z.string().optional() })
);
const Role = /* @__PURE__ */ lazySchema("Role", () =>
  z.object({ released: z.string().optional(), warnings: z.array(z.string()) })
);
const Session = /* @__PURE__ */ lazySchema("Session", () =>
  z.object({ topics: z.array(z.object({ topic: z.string(), source: z.string() })) })
);
const Inbox = /* @__PURE__ */ lazySchema("Inbox", () =>
  z.object({ messages: z.array(z.record(z.string(), z.unknown())) })
);
const Fault = /* @__PURE__ */ lazySchema("Fault", () => z.object({ error: z.string() }));

/**
 * Envoy's own program beside the agent. It holds the session's registration and its role, so the session's
 * topics, its role and its inbox are asked of it. Each request can be sent again: a second one changes nothing more.
 */
export interface ProgramBeside {
  readonly subscribe: (
    topics: readonly string[],
    signal?: AbortSignal
  ) => Promise<z.infer<typeof Subscribed>>;
  /** Without topics it ends every subscription that can end. */
  readonly unsubscribe: (
    topics: readonly string[] | undefined,
    signal?: AbortSignal
  ) => Promise<z.infer<typeof Unsubscribed>>;
  /** It refuses another role than the one that Legion gave the agent. */
  readonly takeRole: (role: string) => Promise<z.infer<typeof Role>>;
  /** Also what Envoy has not registered yet. */
  readonly following: (signal?: AbortSignal) => Promise<z.infer<typeof Session>["topics"]>;
  readonly inbox: (signal?: AbortSignal) => Promise<readonly Readonly<Record<string, unknown>>[]>;
}

export function programBesideAt(socket: string): ProgramBeside {
  const send = async (
    path: string,
    body: object | undefined,
    signal: AbortSignal | undefined
  ): Promise<{ readonly ok: boolean; readonly said: unknown }> => {
    for (let tries = 1; ; tries += 1) {
      try {
        const response = await fetch(`http://envoy${path}`, {
          unix: socket,
          ...(signal === undefined ? {} : { signal }),
          ...(body === undefined ? {} : { method: "POST", body: JSON.stringify(body) }),
        });
        return { ok: response.ok, said: await response.json() };
      } catch (error) {
        signal?.throwIfAborted();
        if (tries === TRIES) {
          throw new Error(`Envoy's program does not answer: ${messageFor(error)}`);
        }
      }
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, TRY_AGAIN_MS);
      await promise;
    }
  };
  const ask = async <T>(
    answer: z.ZodType<T>,
    path: string,
    body?: object,
    signal?: AbortSignal
  ): Promise<T> => {
    const { ok, said } = await send(path, body, signal);
    if (!ok) throw new Error(Fault.parse(said).error);
    return answer.parse(said);
  };
  // A change that waits for the program would otherwise undo the one that the agent asked for after it.
  let changes: Promise<unknown> = Promise.resolve();
  const change: typeof ask = (...request) => {
    const own = changes.then(() => ask(...request));
    changes = own.catch(() => undefined);
    return own;
  };
  return {
    subscribe: (topics, signal) => change(Subscribed, "/subscribe", { topics }, signal),
    unsubscribe: (topics, signal) => change(Unsubscribed, "/unsubscribe", { topics }, signal),
    takeRole: (role) => change(Role, "/role", { role }),
    following: async (signal) => (await ask(Session, "/session", undefined, signal)).topics,
    inbox: async (signal) =>
      (await ask(Inbox, `/inbox?limit=${INBOX_MOST}`, undefined, signal)).messages,
  };
}
