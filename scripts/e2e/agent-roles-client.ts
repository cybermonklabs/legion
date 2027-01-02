#!/usr/bin/env bun
import { readdirSync } from "node:fs";
import { connect, type Socket } from "node:net";

const usage = `agent-roles-client.ts: one call to the agents of the pod that it runs in, for agent-roles.sh

  bun run - roles <agent-roles-client.ts
      {ROLE: {"program", "session", "given", "runs"}}: of each role, the name that its program gives
      itself, the session, the messages that it got, and the commands that its shell ran to their end
  bun run - read ROLE <agent-roles-client.ts
      {"program", "session", "log", "lines": [...]}: the conversation of the role. Each line has n, its
      number in the log, at, Unix milliseconds or null for a line from before this start, kind and text.
      The kinds are user, agent, tool, compaction, turn and other. A line of a shell call has runs, the
      commands in it, and done, which is true when the call ended without an error
  bun run - say ROLE TEXT <agent-roles-client.ts
      {"message", "log", "from"}: writes TEXT as a person, and ends when the conversation has the message.
      from is the last line before it
  bun run - ask ROLE METHOD PARAMS <agent-roles-client.ts
      {"result", "error"}: one request of a person, with the ID of the session added to PARAMS
  bun agent-roles-client.ts lines <NOTICES
      the lines that read makes of these notices. It joins no agent

It joins the agent on the socket that Legion's launcher opens for more ACP clients, in the directory of the agent's
home. That is the agent's role, or, for an agent in a free place of the pod, the name of the place or of the task:
it is what ROLE means above.`;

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

const reserved = new Set(["then", "elif", "else", "do", "time"]);
const opens = new Set(["if", "while", "until", "for", "select", "case", "{"]);
const closes = new Set(["fi", "done", "esac", "}"]);
const carriers = new Set(["env", "exec", "command", "nohup", "timeout"]);
const assigns = /^[A-Za-z_]\w*\+?=/;
const surely = new Set(["cd", "export", "set", "true", ":"]);

interface Ran {
  command: string;
  ifLast: boolean;
}

function commandsIn(script: string): Ran[] {
  const found: Ran[] = [];
  let at = 0;
  let doubt = 0;
  let behind = false;
  let over = false;

  const dropIfLast = (from: number) => {
    found.push(...found.splice(from).filter((ran) => !ran.ifLast));
  };

  const leading = (words: string[]): string[] => {
    const [first] = words;
    if (first === undefined) return words;
    if (first === "function") return leading(words.slice(2));
    if (opens.has(first)) doubt++;
    else if (closes.has(first)) doubt--;
    else if (!reserved.has(first) && !assigns.test(first)) return words;
    return leading(words.slice(1));
  };

  const add = (words: string[]) => {
    let rest = leading(words);
    const unsure = over || doubt > 0;
    if (rest[0] === "exit" && (rest[1] === "0" || (rest.length === 1 && doubt === 0))) over = true;
    if (rest[0] === "exec" && rest.length > 1) over = true;
    if (unsure) return;
    for (;;) {
      while (rest.length > 0 && assigns.test(rest[0])) rest = rest.slice(1);
      const name = (rest[0] ?? "").replace(/^.*\//, "");
      if (!carriers.has(name)) {
        const flag = rest.findIndex((word, i) => i > 0 && /^-[a-z]*c$/.test(word));
        if (/^(ba|da|z)?sh$/.test(name) && flag > 0)
          for (const { command, ifLast } of commandsIn(rest[flag + 1] ?? ""))
            found.push({ command, ifLast: ifLast || behind });
        else if (name) found.push({ command: [name, ...rest.slice(1)].join(" "), ifLast: behind });
        return;
      }
      rest = rest.slice(1);
      while (/^(-|\d+(\.\d+)?[smhd]?$)/.test(rest[0] ?? "")) rest = rest.slice(1);
    }
  };

  const quoted = (): string => {
    let text = "";
    for (at++; at < script.length && script[at] !== '"'; ) {
      if (script[at] === "\\") {
        text += script[at + 1] ?? "";
        at += 2;
      } else text += inner() ?? script[at++];
    }
    at++;
    return text;
  };

  const inner = (): string | undefined => {
    const end = script.startsWith("$(", at) ? ")" : "`";
    if (end === "`" && script[at] !== "`") return undefined;
    at += end === ")" ? 2 : 1;
    nested(end);
    return "$()";
  };

  const nested = (end: string) => {
    const before = { behind, over, from: found.length };
    behind = false;
    block(end);
    dropIfLast(before.from);
    if (before.behind) for (const ran of found.slice(before.from)) ran.ifLast = true;
    behind = before.behind;
    over = before.over;
  };

  const word = (end: string): string => {
    let text = "";
    while (at < script.length && !/[\s;&|()<>]/.test(script[at]) && script[at] !== end) {
      const c = script[at];
      if (c === "'") {
        const close = script.indexOf("'", at + 1);
        text += script.slice(at + 1, close < 0 ? undefined : close);
        at = close < 0 ? script.length : close + 1;
      } else if (c === '"') text += quoted();
      else if (c === "\\") {
        text += script[at + 1] === "\n" ? "" : (script[at + 1] ?? "");
        at += 2;
      } else text += inner() ?? script[at++];
    }
    return text;
  };

  const block = (end: string) => {
    let words: string[] = [];
    let ends: string[] = [];
    let start = found.length;
    let joined = false;
    let either = false;
    const finish = () => {
      if (words.length > 0) joined = false;
      add(words);
      words = [];
    };
    const endList = (goesOn: boolean) => {
      if (either) doubt--;
      if (goesOn) dropIfLast(start);
      either = false;
      behind = false;
      start = found.length;
    };
    while (at < script.length) {
      const c = script[at];
      if (c === end) {
        at++;
        break;
      }
      if (c === "\n") {
        at++;
        finish();
        for (const last of ends) {
          for (let line = ""; at < script.length && line !== last; ) {
            const stop = script.indexOf("\n", at);
            line = script.slice(at, stop < 0 ? undefined : stop).trim();
            at = stop < 0 ? script.length : stop + 1;
          }
        }
        ends = [];
        if (!joined) endList(/\S/.test(script.slice(at)));
      } else if (/\s/.test(c)) at++;
      else if (script.startsWith("\\\n", at)) at += 2;
      else if (c === "#") while (at < script.length && script[at] !== "\n") at++;
      else if (c === "<" || c === ">") {
        const sign = /^(<<<|<<-?|[<>]\(|[<>]+[&|]?)/.exec(script.slice(at))?.[0] ?? c;
        at += sign.length;
        if (sign.endsWith("(")) {
          nested(")");
          continue;
        }
        if (/^\d+$/.test(words.at(-1) ?? "") && /\d/.test(script[at - sign.length - 1]))
          words.pop();
        while (script[at] === " ") at++;
        const target = word(end);
        if (sign === "<<" || sign === "<<-") ends.push(target);
      } else if (script.startsWith("&>", at)) at++;
      else if (c === "(") {
        at++;
        const empty = /^\s*\)/.exec(script.slice(at));
        if (empty && (words.length === 1 || words[0] === "function")) {
          at += empty[0].length;
          words = [];
          continue;
        }
        finish();
        doubt++;
        nested(")");
        doubt--;
      } else if (/[;&|)]/.test(c)) {
        const sign = /^(&&|\|[|&]?|;[;&]+|.)/.exec(script.slice(at))?.[0] ?? c;
        at += sign.length;
        const left = words.find((each) => !assigns.test(each)) ?? "true";
        finish();
        if (sign === "||" || sign === "&") found.length = start;
        if (sign === "||" && !either) {
          either = true;
          doubt++;
        }
        joined = sign === "&&" || sign.startsWith("|");
        if (sign === "&&" && !surely.has(left)) behind = true;
        if (!joined) endList(/\S/.test(script.slice(at)));
      } else words.push(word(end));
    }
    finish();
    endList(false);
  };

  block("");
  return found;
}

const shells = new Set(["Bash", "bash", "shell", "exec_command"]);

function linesOf(notices: Notice[]): Json[] {
  const calls = new Map<unknown, Update>();
  for (const { update = {} } of notices) {
    if (!/^tool_call/.test(update.sessionUpdate ?? "")) continue;
    const known = calls.get(update.toolCallId) ?? {};
    const input = { ...(known.rawInput as Json), ...(update.rawInput as Json) };
    const meta = { ...known._meta, ...update._meta };
    calls.set(update.toolCallId, { ...known, ...update, rawInput: input, _meta: meta });
  }
  return notices.map((notice) => {
    const line = lineOf(notice);
    const call = line.kind === "tool" ? calls.get(line.call) : undefined;
    const script = (call?.rawInput as Json | undefined)?.command;
    if (call?.kind !== "execute" || typeof script !== "string") return line;
    if (call.name !== undefined && !shells.has(String(call.name))) return line;
    const code = (call._meta?.terminal_exit as Json | undefined)?.exit_code ?? 0;
    return {
      ...line,
      runs: commandsIn(script).map((ran) => ran.command),
      done: call.status === "completed" && code === 0,
    };
  });
}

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
    case "agent_message_chunk": {
      const text = textOf(update.content);
      if (/^(Soft c|C)ompacted\. Tokens: \d+ -> \d+/.test(text))
        return { ...line, kind: "compaction", status: "completed" };
      return { ...line, kind: "agent", text };
    }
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

async function say(role: string, text: string): Promise<Json> {
  const until = Date.now() + 1_800_000;
  for (;;) {
    const agent = await Agent.join(role);
    const { log, last } = await agent.attach(true);
    const message = crypto.randomUUID();
    const answered = agent.ask("session/prompt", {
      sessionId: agent.session,
      prompt: [{ type: "text", text }],
      _meta: { [`${space}/deliveryId`]: message },
    });
    const end: { over: boolean; refused?: Json } = { over: false };
    void answered.then(({ error }) => {
      end.refused = error;
      end.over = true;
    });
    const there = () =>
      agent.live.map(lineOf).some((line) => line.kind === "user" && line.message === message);
    while (!end.over && !there()) await Bun.sleep(200);
    if (!end.refused) return { message, log, from: last };
    const busy = (end.refused.data as Json | undefined)?.reason === "session_busy";
    if (!busy || Date.now() > until)
      throw new Error(`the agent refused the message: ${JSON.stringify(end.refused)}`);
    agent.end();
    await Bun.sleep(5_000);
  }
}

async function call(verb: string, role: string, rest: string[]): Promise<unknown> {
  if (verb === "lines") return linesOf((await Bun.stdin.json()) as Notice[]);
  if (verb === "say") return await say(role, rest[0]);
  if (verb === "roles") {
    const roles: Json = {};
    for (const each of readdirSync(homes)) {
      const agent = await Agent.join(each).catch(() => undefined);
      if (!agent) continue;
      const program = await agent.program();
      const { first, last } = await agent.attach(false);
      const lines = linesOf(await agent.history(first, last));
      const seen = lines.flatMap(({ n, kind, text, done, runs }): Json[] =>
        kind === "user" ? [{ n, given: text }] : done ? [{ n, runs }] : []
      );
      roles[each] = { program, session: agent.session, lines: seen };
      agent.end();
    }
    return roles;
  }
  const agent = await Agent.join(role);
  switch (verb) {
    case "read": {
      const program = await agent.program();
      const { log, first, last } = await agent.attach(false);
      const lines = linesOf(await agent.history(first, last));
      return { program, session: agent.session, log, lines };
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
