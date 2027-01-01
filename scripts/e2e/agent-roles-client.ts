#!/usr/bin/env bun
import { readdirSync } from "node:fs";
import { connect, type Socket } from "node:net";

const usage = `agent-roles-client.ts: one call to the agents of the pod that it runs in, for agent-roles.sh

  bun run - who <agent-roles-client.ts
      {ROLE: NAME}: the name that the program of each role gives itself
  bun run - read ROLE <agent-roles-client.ts
      {"program", "session", "log", "lines": [...]}: the conversation of the role. Each line has n, its
      number in the log, at, Unix milliseconds or null for a line from before this start, kind and text.
      The kinds are user, agent, tool, compaction, turn and other
  bun run - say ROLE TEXT <agent-roles-client.ts
      {"message", "log", "from"}: writes TEXT as a person, and ends when the conversation has the message.
      from is the last line before it
  bun run - ask ROLE METHOD PARAMS <agent-roles-client.ts
      {"result", "error"}: one request of a person, with the ID of the session added to PARAMS

It joins the agent on the socket that Legion's launcher opens for more ACP clients.`;

const space = "dev.theorem.legion";
const homes = process.env.AGENT_ROLES_HOMES ?? "/var/run/legion/roles/.homes";
const person = "person:agent-roles";

type Json = Record<string, unknown>;
type Update = Json & { sessionUpdate?: string; _meta?: Json };
type Notice = { sessionId?: string; update?: Update; _meta?: Json };
type Answer = { id?: number; result?: Json; error?: Json; method?: string; params?: Notice };

class Agent {
  private next = 1;
  private readonly waiting = new Map<number, (answer: Answer) => void>();
  readonly live: Notice[] = [];
  session = "";

  private constructor(private readonly socket: Socket) {
    let rest = "";
    socket.setEncoding("utf8");
    socket.on("data", (data: string) => {
      const lines = (rest + data).split("\n");
      rest = lines.pop() ?? "";
      for (const line of lines) {
        const answer = JSON.parse(line) as Answer;
        if (answer.method === "session/update" && answer.params) this.live.push(answer.params);
        else if (answer.id !== undefined) this.waiting.get(answer.id)?.(answer);
      }
    });
    socket.on("close", () => {
      for (const give of this.waiting.values()) give({ error: { message: "the agent hung up" } });
    });
  }

  static join(role: string): Promise<Agent> {
    const { promise, resolve, reject } = Promise.withResolvers<Agent>();
    const socket = connect(`${homes}/${role}/acp.sock`);
    socket.once("error", reject);
    socket.once("connect", () => resolve(new Agent(socket)));
    return promise;
  }

  ask(method: string, params: Json): Promise<Answer> {
    const id = this.next++;
    const { promise, resolve } = Promise.withResolvers<Answer>();
    this.waiting.set(id, resolve);
    this.socket.write(`${JSON.stringify({ jsonrpc: "2.0", id, method, params })}\n`);
    return promise;
  }

  async need(method: string, params: Json): Promise<Json> {
    const { result, error } = await this.ask(method, params);
    if (!result) throw new Error(`${method}: ${JSON.stringify(error)}`);
    return result;
  }

  async program(): Promise<string> {
    const hello = await this.need("initialize", { protocolVersion: 1, clientCapabilities: {} });
    return String((hello.agentInfo as Json | undefined)?.name ?? "");
  }

  async attach(write: boolean): Promise<{ log: string; first: number; last: number }> {
    const meta: Json = write
      ? { [`${space}/access`]: "write", [`${space}/actingFor`]: person }
      : {};
    const joined = await this.need("session/attach", { _meta: meta });
    const said = (joined._meta ?? {}) as Json;
    this.session = String(joined.sessionId);
    return {
      log: String(said[`${space}/log`]),
      first: Number(said[`${space}/first`]),
      last: Number(said[`${space}/last`]),
    };
  }

  async history(first: number, last: number): Promise<Notice[]> {
    const parts: Notice[][] = [];
    for (let to = last; to >= Math.max(first, 1); ) {
      const part = await this.need("_session/history", {
        sessionId: this.session,
        from: Math.max(first, 1),
        to,
      });
      parts.unshift(part.updates as Notice[]);
      to = Number(part.from) - 1;
    }
    return parts.flat();
  }

  end(): void {
    this.socket.destroy();
  }
}

const textOf = (content: unknown): string => {
  if (Array.isArray(content)) return content.map(textOf).join("\n");
  const part = (content ?? {}) as Json;
  return typeof part.text === "string" ? part.text : part.content ? textOf(part.content) : "";
};

const metaOf = (notice: Notice, key: string): unknown =>
  notice._meta?.[`${space}/${key}`] ?? notice.update?._meta?.[`${space}/${key}`] ?? null;

function lineOf(notice: Notice): Json {
  const update = notice.update ?? {};
  const line: Json = {
    n: metaOf(notice, "line"),
    at: metaOf(notice, "at"),
    kind: "other",
    text: "",
  };
  switch (update.sessionUpdate) {
    case "user_message_chunk":
      return {
        ...line,
        kind: "user",
        text: textOf(update.content),
        message: update.messageId ?? metaOf(notice, "deliveryId"),
        who: metaOf(notice, "actingFor"),
      };
    case "agent_message_chunk":
      return { ...line, kind: "agent", text: textOf(update.content) };
    case "tool_call":
    case "tool_call_update": {
      const input = update.rawInput === undefined ? "" : JSON.stringify(update.rawInput);
      const output = update.rawOutput === undefined ? "" : JSON.stringify(update.rawOutput);
      return {
        ...line,
        kind: "tool",
        call: update.toolCallId,
        input: `${update.title ?? ""} ${input}`.trim(),
        text: `${textOf(update.content)} ${output}`.trim(),
      };
    }
    case "compaction_update":
      return { ...line, kind: "compaction", status: update.status };
    case "turn_complete":
      return { ...line, kind: "turn", message: update.messageId ?? "", stop: update.stopReason };
    default:
      return line;
  }
}

async function call(verb: string, role: string, rest: string[]): Promise<unknown> {
  if (verb === "who") {
    const named: Json = {};
    for (const each of readdirSync(homes)) {
      const agent = await Agent.join(each).catch(() => undefined);
      if (!agent) continue;
      named[each] = await agent.program();
      agent.end();
    }
    return named;
  }
  const agent = await Agent.join(role);
  switch (verb) {
    case "read": {
      const program = await agent.program();
      const { log, first, last } = await agent.attach(false);
      const lines = (await agent.history(first, last)).map(lineOf);
      return { program, session: agent.session, log, lines };
    }
    case "say": {
      const { log, last } = await agent.attach(true);
      const message = crypto.randomUUID();
      const answered = agent.ask("session/prompt", {
        sessionId: agent.session,
        prompt: [{ type: "text", text: rest[0] }],
        _meta: { [`${space}/deliveryId`]: message },
      });
      let refused: Json | undefined;
      let over = false;
      void answered.then(({ error }) => {
        refused = error;
        over = true;
      });
      const there = () =>
        agent.live.map(lineOf).some((line) => line.kind === "user" && line.message === message);
      while (!over && !there()) await Bun.sleep(200);
      if (refused) throw new Error(`the agent refused the message: ${JSON.stringify(refused)}`);
      return { message, log, from: last };
    }
    case "ask": {
      await agent.attach(true);
      const params = JSON.parse(rest[1]) as Json;
      if (rest[0] === "session/prompt")
        params._meta = { [`${space}/deliveryId`]: crypto.randomUUID() };
      const { result = null, error = null } = await agent.ask(rest[0], {
        sessionId: agent.session,
        ...params,
      });
      return { result, error };
    }
    default:
      throw new Error(usage);
  }
}

const [verb = "", role = "", ...rest] = process.argv.slice(2);
try {
  console.log(JSON.stringify(await call(verb, role, rest)));
  process.exit(0);
} catch (error) {
  console.error(error instanceof Error ? error.message : String(error));
  process.exit(1);
}
