import { randomUUID } from "node:crypto";
import { headers, type NatsConnection } from "@nats-io/transport-node";

export const relaySubject = (session: string, part: string) => `envoy.acp.${session}.${part}`;

export function piece(n: number, reply: string, line: string) {
  const set = headers();
  for (const [name, value] of [
    ["Acp", "data"],
    ["Acp-N", `${n}`],
    ["Acp-Taken", "0"],
    ["Acp-Room", `${256 << 10}`],
  ])
    set.set(name, value);
  return { options: { headers: set, reply }, data: line === "" ? "" : `${line}\n` };
}

export const request = (id: number | undefined, method: string, params: object) =>
  JSON.stringify({ jsonrpc: "2.0", ...(id === undefined ? {} : { id }), method, params });

const key = (name: string) => `dev.theorem.legion/${name}`;
const person = "person:grace@example.com";

export const stopOf = (conversation: string, turn: string) => ({
  method: "session/cancel",
  params: { sessionId: conversation, _meta: { [key("turn")]: turn } },
});

export const shellOf = (conversation: string, command: string) => ({
  method: "_session/shell",
  params: {
    sessionId: conversation,
    command,
    _meta: { [key("actingFor")]: person, [key("deliveryId")]: randomUUID() },
  },
});

export const joinOf = (writes: boolean) => ({
  method: "session/attach",
  params: {
    historyPolicy: "pending_only",
    _meta: writes ? { [key("access")]: "write", [key("actingFor")]: person } : {},
  },
});

type Asked = { method: string; params: object };
type Answer = { id?: number; result?: Record<string, unknown>; error?: unknown };

export async function dial(nc: NatsConnection, session: string) {
  const up = relaySubject(session, `up.${randomUUID()}`);
  const answers = new Map<number, (answer: Answer) => void>();
  const opened = Promise.withResolvers<string>();
  let text = "";
  const subscription = nc.subscribe(up, {
    callback: (error, message) => {
      if (error) return opened.reject(error);
      const kind = message.headers?.get("Acp");
      if (kind === "opened") return opened.resolve(message.string());
      if (kind !== "data") return opened.reject(new Error(`the relay: ${kind}: ${message.string()}`));
      const lines = (text + message.string()).split("\n");
      text = lines.pop() ?? "";
      for (const line of lines) {
        const answer = JSON.parse(line) as Answer & { method?: string };
        if (answer.method === undefined && answer.id !== undefined) answers.get(answer.id)?.(answer);
      }
    },
  });
  nc.publish(relaySubject(session, "open"), "", { reply: up });
  const limit = setTimeout(() => opened.reject(new Error("the relay: nobody opened in 15 s")), 15_000);
  const down = await opened.promise.finally(() => clearTimeout(limit));
  let sent = 0;
  let asked = 0;
  const say = (line: string) => {
    const { data, options } = piece(++sent, up, line);
    nc.publish(down, data, options);
  };
  const alive = setInterval(() => say(""), 5000);
  return {
    down,
    notify: ({ method, params }: Asked) => say(request(undefined, method, params)),
    async call({ method, params }: Asked, ms = 30_000): Promise<Record<string, unknown>> {
      const id = ++asked;
      const came = Promise.withResolvers<Answer>();
      answers.set(id, came.resolve);
      const late = setTimeout(() => came.reject(new Error(`no answer to ${method} in ${ms} ms`)), ms);
      say(request(id, method, params));
      const { result, error } = await came.promise.finally(() => clearTimeout(late));
      if (error) throw new Error(`${method}: ${JSON.stringify(error)}`);
      return result ?? {};
    },
    close() {
      clearInterval(alive);
      subscription.unsubscribe();
    },
  };
}
