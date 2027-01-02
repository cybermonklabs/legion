import { appendFileSync, mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

/** A message with this mark is for no model: serveModel answers it with the call and the words that it asks for. */
export const played = "[[played]]";

type Asked = {
  model?: string;
  tools?: { name: string; input_schema?: { required?: string[] } }[];
  messages?: { role?: string; content?: unknown }[];
  input?: { role?: string; content?: unknown }[] | string;
};

const stream = (events: { type: string }[]) =>
  new Response(
    events.map((each) => `event: ${each.type}\ndata: ${JSON.stringify(each)}\n\n`).join(""),
    { headers: { "content-type": "text/event-stream" } }
  );

function message(model: string, text: string): Response {
  const usage = { input_tokens: 10, output_tokens: 1 };
  const empty = { type: "message", role: "assistant", content: [], stop_reason: null, usage };
  const id = `msg_${crypto.randomUUID()}`;
  return stream([
    { type: "message_start", message: { ...empty, id, model, stop_sequence: null } },
    { type: "content_block_start", index: 0, content_block: { type: "text", text: "" } },
    { type: "content_block_delta", index: 0, delta: { type: "text_delta", text } },
    { type: "content_block_stop", index: 0 },
    { type: "message_delta", delta: { stop_reason: "end_turn", stop_sequence: null }, usage },
    { type: "message_stop" },
  ] as { type: string }[]);
}

function toolCall(model: string, name: string, input: object): Response {
  const usage = { input_tokens: 10, output_tokens: 1 };
  const empty = { type: "message", role: "assistant", content: [], stop_reason: null, usage };
  const use = { type: "tool_use", id: `toolu_${crypto.randomUUID().replaceAll("-", "")}`, name };
  const delta = { type: "input_json_delta", partial_json: JSON.stringify(input) };
  return stream([
    {
      type: "message_start",
      message: { ...empty, id: `msg_${crypto.randomUUID()}`, model, stop_sequence: null },
    },
    { type: "content_block_start", index: 0, content_block: { ...use, input: {} } },
    { type: "content_block_delta", index: 0, delta },
    { type: "content_block_stop", index: 0 },
    { type: "message_delta", delta: { stop_reason: "tool_use", stop_sequence: null }, usage },
    { type: "message_stop" },
  ] as { type: string }[]);
}

const textsOf = (content: unknown): string[] =>
  typeof content === "string"
    ? [content]
    : Array.isArray(content)
      ? content.flatMap((each: { text?: unknown }) =>
          typeof each.text === "string" ? [each.text] : []
        )
      : [];

/** The answer to the newest message with the mark `played`: its command as a call of the shell tool, and after the result its words. */
function play({ model = "", messages = [], tools = [] }: Asked): Response | undefined {
  const users = messages.flatMap(({ role, content }) => (role === "user" ? [content] : []));
  const at = users.findLastIndex((content) => textsOf(content).some((text) => text.includes(played)));
  if (at < 0) return undefined;
  const text = textsOf(users[at]).findLast((each) => each.includes(played)) ?? "";
  const command = /wait for its end: (.+)/.exec(text)?.[1];
  const words = /reply with exactly this text: (\w+)/.exec(text)?.[1];
  const shell = tools.find(({ name }) => /^bash$/i.test(name));
  if (!command || !words || !shell) return message(model, `no play of ${shell?.name}: ${command}`);
  const ran = users
    .slice(at)
    .some((content) => JSON.stringify(content ?? "").includes('"type":"tool_result"'));
  if (ran) return message(model, words);
  const named = (shell.input_schema?.required ?? []).filter((name) => name !== "command");
  return toolCall(model, shell.name, {
    ...Object.fromEntries(named.map((name) => [name, "the probe of this test"])),
    command,
    timeout: shell.name === "Bash" ? 280_000 : 280,
  });
}

function response(model: string, text: string): Response {
  const own = { id: `resp_${crypto.randomUUID()}`, object: "response", model };
  const part = { type: "output_text", text, annotations: [] };
  const id = `msg_${crypto.randomUUID()}`;
  const item = { type: "message", id, role: "assistant", status: "completed", content: [part] };
  const at = { output_index: 0, item_id: id, content_index: 0 };
  const usage = {
    input_tokens: 10,
    output_tokens: 1,
    total_tokens: 11,
    input_tokens_details: { cached_tokens: 0 },
    output_tokens_details: { reasoning_tokens: 0 },
  };
  const begun = { ...item, status: "in_progress", content: [] };
  const events = [
    { type: "response.created", response: { ...own, status: "in_progress", output: [] } },
    { type: "response.output_item.added", output_index: 0, item: begun },
    { type: "response.content_part.added", ...at, part: { ...part, text: "" } },
    { type: "response.output_text.delta", ...at, delta: text },
    { type: "response.output_text.done", ...at, text },
    { type: "response.content_part.done", ...at, part },
    { type: "response.output_item.done", output_index: 0, item },
    { type: "response.completed", response: { ...own, status: "completed", output: [item], usage } },
  ];
  return stream(events.map((each, sequence_number) => ({ ...each, sequence_number })));
}

const reasons = /"type": ?"(thinking_delta|response\.reasoning(_summary)?_text\.delta)"/;
const goesOn =
  /"type": ?"(text_delta|input_json_delta|response\.(output_text|function_call_arguments|custom_tool_call_input)\.delta)"/;

async function keep(answer: ReadableStream<Uint8Array>, file: string) {
  const decoder = new TextDecoder();
  const times: { reasoned?: number; wentOn?: number; cut?: string } = {};
  let text = "";
  try {
    for await (const chunk of answer) {
      const before = text.length;
      text += decoder.decode(chunk, { stream: true });
      const news = text.slice(Math.max(0, before - 200));
      if (!times.reasoned && reasons.test(news)) times.reasoned = Date.now();
      if (!times.wentOn && goesOn.test(news)) times.wentOn = Date.now();
    }
  } catch (error) {
    times.cut = String(error);
  }
  await Bun.write(file, text);
  return times;
}

/**
 * Stands before the model for agent-view-pods.ts. It keeps the body of each request in OUT/bodies, and answers the
 * many short messages of the case "long" itself: those ask for one word behind the mark "[[fill N]]". It also plays the
 * model for a message with the mark `played`, in Oh My Pi and Claude Code.
 */
export function serveModel(gateway: string, out: string): Bun.Server<undefined> {
  const bodies = join(out, "bodies");
  const answers = join(out, "answers");
  for (const directory of [bodies, answers]) mkdirSync(directory, { recursive: true });
  const line = (value: object) =>
    appendFileSync(
      join(out, "model.jsonl"),
      `${JSON.stringify({ at: new Date().toISOString(), ...value })}\n`
    );
  let count = 0;
  return Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    idleTimeout: 255,
    async fetch(request) {
      const { pathname, search } = new URL(request.url);
      const body = request.method === "GET" ? undefined : await request.text();
      const kind = /\/(messages|responses)$/.exec(pathname)?.[1];
      const n = ++count;
      if (body && kind) {
        writeFileSync(join(bodies, `${n}`), body);
        const asked = JSON.parse(body) as Asked;
        const rows = asked.messages ?? (Array.isArray(asked.input) ? asked.input : []);
        const last = JSON.stringify(rows.findLast(({ role }) => role === "user")?.content ?? "");
        line({ n, path: pathname, model: asked.model, rows: rows.length, last: last.slice(-160) });
        const fill = /\[\[fill (\d+)\]\][^"]*: (\w+)/.exec(last);
        if (fill)
          return (kind === "messages" ? message : response)(asked.model ?? "", fill[2]);
        const own = kind === "messages" ? play(asked) : undefined;
        if (own) {
          line({ n, played: true });
          return own;
        }
      }
      const headers = new Headers(request.headers);
      for (const name of ["host", "content-length", "accept-encoding"]) headers.delete(name);
      try {
        const answer = await fetch(`${gateway.replace(/\/+$/, "")}${pathname}${search}`, {
          method: request.method,
          headers,
          body,
          signal: request.signal,
        });
        line({ n, status: answer.status });
        const given = new Headers(answer.headers);
        for (const name of ["content-encoding", "content-length", "transfer-encoding"])
          given.delete(name);
        const [own, kept] = kind && answer.body ? answer.body.tee() : [answer.body, undefined];
        if (kept)
          void keep(kept, join(answers, `${n}`))
            .then((times) => line({ n, ...times }))
            .catch((error) => line({ n, unkept: String(error) }));
        return new Response(own, { status: answer.status, headers: given });
      } catch (error) {
        line({ n, failed: String(error) });
        return new Response(String(error), { status: 502 });
      }
    },
  });
}
