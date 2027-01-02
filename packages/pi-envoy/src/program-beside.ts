import { ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { lazySchema } from "@legion/contracts/lazy-schema";
import { LoggableError, messageFor } from "@legion/envoy-client/errors";
import type { SubscribeAnswer, UnsubscribeAnswer } from "@legion/envoy-client/host/follow-answers";
import type { SessionRegistry } from "@legion/envoy-client/host/session-registry";
import { machineID } from "@legion/envoy-client/machine";
import { expandSubscriptionTopics } from "@legion/envoy-client/transport";
import { z } from "zod";

export const PROGRAM_SOCKET_VAR = "ENVOY_AGENT_SOCKET";

const TRY_AGAIN_MS = 250;
const TRIES = 40;

export const ROLE_HELD_WAIT_MS = 90_000;
const ROLE_HELD_LOOK_MS = 500;

const SubscribedSchema = /* @__PURE__ */ lazySchema("SubscribedSchema", () =>
  z.object({
    added: z.array(z.string()),
    already: z.array(z.string()),
    refused: z.array(z.object({ topic: z.string(), reason: z.string() })),
    warnings: z.array(z.string()),
    registration_error: z.string().optional(),
  })
);
const UnsubscribedSchema = /* @__PURE__ */ lazySchema("UnsubscribedSchema", () =>
  z.object({
    removed: z.array(z.string()),
    kept: z.array(z.string()),
    registration_error: z.string().optional(),
  })
);
const TakenRoleSchema = /* @__PURE__ */ lazySchema("TakenRoleSchema", () =>
  z.object({ released: z.string().optional(), warnings: z.array(z.string()) })
);
const ProgramSessionSchema = /* @__PURE__ */ lazySchema("ProgramSessionSchema", () =>
  z.object({
    session: z.string(),
    machine_id: z.string(),
    dir: z.string(),
    role: z.string().optional(),
    topics: z.array(z.object({ topic: z.string(), source: z.enum(["registry", "live", "both"]) })),
    registration_error: z.string().optional(),
  })
);
const ReceivedSchema = /* @__PURE__ */ lazySchema("ReceivedSchema", () =>
  z.object({ messages: z.array(z.record(z.string(), z.unknown())) })
);
const FaultSchema = /* @__PURE__ */ lazySchema("FaultSchema", () =>
  z.object({ error: z.string() })
);

type Received = z.infer<typeof ReceivedSchema>["messages"];

export interface ProgramBeside {
  readonly subscribe: (topics: readonly string[], signal?: AbortSignal) => Promise<SubscribeAnswer>;
  readonly unsubscribe: (
    topics: readonly string[] | undefined,
    signal?: AbortSignal
  ) => Promise<UnsubscribeAnswer>;
  readonly takeRole: (
    role: string,
    signal?: AbortSignal
  ) => Promise<z.infer<typeof TakenRoleSchema>>;
  readonly session: (signal?: AbortSignal) => Promise<z.infer<typeof ProgramSessionSchema>>;
  readonly inbox: (signal?: AbortSignal) => Promise<Received>;
}

export function programBesideAt(socket: string): ProgramBeside {
  const send = async (
    path: string,
    body: object | undefined,
    signal: AbortSignal | undefined
  ): Promise<{ readonly ok: boolean; readonly said: unknown }> => {
    if (socket === "") {
      throw new LoggableError(
        `Envoy's program beside the agent cannot be asked: ${PROGRAM_SOCKET_VAR} is not set`
      );
    }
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
          throw new LoggableError(`Envoy's program does not answer: ${messageFor(error)}`);
        }
      }
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, TRY_AGAIN_MS);
      await promise;
    }
  };
  const ask = async <T>(
    answer: { readonly parse: (said: unknown) => T },
    path: string,
    signal: AbortSignal | undefined,
    body?: object
  ): Promise<T> => {
    const { ok, said } = await send(path, body, signal);
    if (!ok) throw new LoggableError(FaultSchema.parse(said).error);
    return answer.parse(said);
  };
  return {
    subscribe: (topics, signal) => ask(SubscribedSchema, "/subscribe", signal, { topics }),
    unsubscribe: (topics, signal) => ask(UnsubscribedSchema, "/unsubscribe", signal, { topics }),
    takeRole: (role, signal) => ask(TakenRoleSchema, "/role", signal, { role }),
    session: (signal) => ask(ProgramSessionSchema, "/session", signal),
    inbox: async (signal) => (await ask(ReceivedSchema, "/inbox", signal)).messages,
  };
}

export function registryBeside(program: ProgramBeside, session: () => string): SessionRegistry {
  return {
    setRole: async () => ({ claimed: true, warnings: [] }),
    getRole: async (role) => ({
      role,
      holder: session(),
      last_seen: Date.now(),
      state: "live",
    }),
    unsubscribe: async ({ topics }) => {
      const followed = topics.filter((topic) => !topic.startsWith(ROLE_TOPIC_PREFIX));
      if (followed.length > 0) await program.unsubscribe(followed);
    },
    getInterest: async (sessionID) => ({
      session_id: sessionID,
      machine_id: machineID(),
      dir: "",
      topics: [],
    }),
    unregisterSession: async () => undefined,
  };
}

export async function subscribeNoticeBeside(
  program: ProgramBeside,
  topic: string
): Promise<string | undefined> {
  const { refused, registration_error } = await program.subscribe(
    expandSubscriptionTopics([topic])
  );
  const [first] = refused;
  if (first !== undefined) {
    throw new LoggableError(`Envoy refused ${first.topic}: ${first.reason}`);
  }
  return registration_error;
}

export async function roleHeldBeside(
  program: ProgramBeside,
  role: string,
  stillWanted: () => void
): Promise<void> {
  const until = Date.now() + ROLE_HELD_WAIT_MS;
  for (;;) {
    // While the program cannot ask Envoy, as before its first registration, it names the role that
    // Legion gave it whether or not it holds it, and says so in `registration_error`.
    const { role: held, registration_error: trouble } = await program.session();
    if (held === role && trouble === undefined) return;
    if (Date.now() >= until) {
      const heard = trouble ?? (held === undefined ? "it holds no role" : `it holds ${held}`);
      throw new LoggableError(
        `Envoy's program beside the agent does not hold role ${role} after ${ROLE_HELD_WAIT_MS / 1000} s (${heard}), and only the role's holder may follow its notice lane`
      );
    }
    const { promise, resolve } = Promise.withResolvers<void>();
    setTimeout(resolve, ROLE_HELD_LOOK_MS);
    await promise;
    stillWanted();
  }
}

export async function unsubscribeBeside(
  program: ProgramBeside,
  named: readonly string[] | undefined,
  notices: readonly string[],
  signal: AbortSignal | undefined
): Promise<UnsubscribeAnswer> {
  if (named === undefined && notices.length === 0) return program.unsubscribe(undefined, signal);
  const asked =
    named === undefined
      ? (await program.session(signal)).topics.map(({ topic }) => topic)
      : expandSubscriptionTopics(named);
  const leaving = asked.filter((topic) => !notices.includes(topic));
  const answer: UnsubscribeAnswer =
    leaving.length === 0 ? { removed: [], kept: [] } : await program.unsubscribe(leaving, signal);
  return { ...answer, kept: [...answer.kept, ...asked.filter((topic) => notices.includes(topic))] };
}
