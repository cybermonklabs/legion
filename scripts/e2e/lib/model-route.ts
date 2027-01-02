#!/usr/bin/env bun
const usage = `model-route.ts: a server between the agents and the model, which answers on order and keeps a record

  model-route.ts serve PORT UPSTREAM         hands each request on to UPSTREAM, a base URL, and runs until a signal
  model-route.ts answer STATUS ISSUE AGENT   answers each model request of the session AGENT with this HTTP status.
                                             With the status none, the model answers again
  model-route.ts requests ISSUE              prints the model requests so far as JSON, oldest first:
                                             [{"at", "agent", "model", "status", "tools", "first"}...]
  model-route.ts --self-test

answer and requests find the server at MODEL_ROUTE_URL. The server works for one issue, so it does not read ISSUE.
"at" is in Unix milliseconds. "agent" is the session that the request names, or "". "first" is what the user said
before the first answer of the model.`;

type Block = { type?: string; text?: string };
type Said = { role?: string; type?: string; content?: string | Block[] };
type Body = {
  model?: string;
  messages?: Said[];
  input?: Said[] | string;
  tools?: { name?: string; type?: string }[];
  metadata?: { user_id?: string };
  prompt_cache_key?: string;
};
type Asked = {
  at: number;
  agent: string;
  model: string;
  status: number | null;
  tools: string[];
  first: string;
};

const kinds: Record<number, string> = {
  401: "authentication_error",
  429: "rate_limit_error",
  529: "overloaded_error",
};
const isModelRequest = /\/(messages|responses|chat\/completions)$/;
const own = "/model-route/";

function sessionOf(body: Body, headers: Headers): string {
  const user = body.metadata?.user_id ?? "";
  try {
    const { session_id } = JSON.parse(user);
    if (typeof session_id === "string") return session_id;
  } catch {}
  const named = /_session_([0-9a-f-]{36})$/.exec(user)?.[1];
  return (
    named ?? headers.get("session-id") ?? headers.get("session_id") ?? body.prompt_cache_key ?? ""
  );
}

function firstOf(body: Body): string {
  const said = body.messages ?? body.input ?? [];
  if (typeof said === "string") return said;
  const answered = said.findIndex(
    ({ role, type }) => role === "assistant" || (!role && type !== "message")
  );
  return said
    .slice(0, answered < 0 ? undefined : answered)
    .filter(({ role }) => role === "user")
    .flatMap(({ content }) =>
      typeof content === "string" ? [content] : (content ?? []).map(({ text }) => text ?? "")
    )
    .join("\n");
}

export function serve(port: number, upstream: string) {
  const asked: Asked[] = [];
  const answers = new Map<string, number>();

  async function ordered(path: string, request: Request): Promise<Response> {
    if (path === "requests") return Response.json(asked);
    const { status, agent } = (await request.json()) as { status: string; agent: string };
    if (status === "none") answers.clear();
    else answers.set(agent, Number(status));
    return Response.json(null);
  }

  return Bun.serve({
    port,
    hostname: "127.0.0.1",
    idleTimeout: 0,
    maxRequestBodySize: 64 << 20,
    async fetch(request) {
      const { pathname, search } = new URL(request.url);
      if (pathname.startsWith(own)) return ordered(pathname.slice(own.length), request);
      const sent =
        request.method === "GET" || request.method === "HEAD"
          ? undefined
          : await request.arrayBuffer();
      let record: Asked | undefined;
      if (sent && isModelRequest.test(pathname)) {
        const body = JSON.parse(new TextDecoder().decode(sent)) as Body;
        record = {
          at: Date.now(),
          agent: sessionOf(body, request.headers),
          model: body.model ?? "",
          status: answers.get(sessionOf(body, request.headers)) ?? null,
          tools: (body.tools ?? []).map(({ name, type }) => name ?? type ?? ""),
          first: firstOf(body),
        };
        asked.push(record);
        if (record.status !== null) {
          const error = {
            type: kinds[record.status] ?? "api_error",
            message: `model-route answers ${record.status}`,
          };
          return Response.json({ type: "error", error }, { status: record.status });
        }
      }
      const headers = new Headers(request.headers);
      for (const name of ["host", "content-length", "connection"]) headers.delete(name);
      const answer = await fetch(`${upstream.replace(/\/+$/, "")}${pathname}${search}`, {
        method: request.method,
        headers,
        body: sent,
        redirect: "manual",
        decompress: false,
        timeout: false,
        signal: request.signal,
      } as RequestInit);
      if (record) record.status = answer.status;
      return new Response(answer.body, { status: answer.status, headers: answer.headers });
    },
    error(error) {
      console.error("model-route: a request was not handed on:", error);
      return Response.json(
        { type: "error", error: { type: "api_error", message: String(error) } },
        { status: 502 }
      );
    },
  });
}

async function order(path: string, body?: unknown): Promise<unknown> {
  const at = process.env.MODEL_ROUTE_URL;
  if (!at) throw new Error("set MODEL_ROUTE_URL");
  const answer = await fetch(new URL(own + path, at), {
    method: "POST",
    body: JSON.stringify(body ?? null),
  });
  if (!answer.ok) throw new Error(`the route answers ${answer.status}`);
  return answer.json();
}

async function selfTest() {
  const reached: string[] = [];
  const model = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    async fetch(request) {
      reached.push(
        `${new URL(request.url).pathname} ${request.headers.get("x-api-key")} ${(await request.text()).length > 2}`
      );
      return new Response("data: one\n\n", { headers: { "content-type": "text/event-stream" } });
    },
  });
  const route = serve(0, `${model.url}gateway/`);
  process.env.MODEL_ROUTE_URL = String(route.url);
  const claude = {
    model: "m",
    metadata: { user_id: JSON.stringify({ account_uuid: "x", session_id: "s-1" }) },
    tools: [{ name: "Bash" }],
    messages: [
      {
        role: "user",
        content: [
          { type: "text", text: "rules" },
          { type: "text", text: "go" },
        ],
      },
      { role: "assistant", content: "well" },
      { role: "user", content: "later" },
    ],
  };
  const codex = {
    model: "m",
    prompt_cache_key: "s-2",
    tools: [{ type: "web_search" }],
    input: [
      { type: "message", role: "developer", content: [{ type: "input_text", text: "rules" }] },
      { type: "message", role: "user", content: [{ type: "input_text", text: "go" }] },
      { type: "function_call" },
      { type: "message", role: "user", content: [{ type: "input_text", text: "later" }] },
    ],
  };
  const ask = async (path: string, body: unknown) => {
    const answer = await fetch(new URL(path, route.url), {
      method: "POST",
      headers: { "x-api-key": "key" },
      body: JSON.stringify(body),
    });
    return `${answer.status} ${(await answer.text()).slice(0, 9)}`;
  };
  const got: unknown[] = [await ask("/v1/messages", claude)];
  await order("answer", { status: "429", agent: "s-1" });
  got.push(
    await ask("/v1/messages", claude),
    await ask("/v1/responses", codex),
    await ask("/v1/messages/count_tokens", claude)
  );
  await order("answer", { status: "none", agent: "" });
  got.push(await ask("/v1/messages", claude));
  const record = (await order("requests")) as Asked[];
  got.push(
    record.map(({ agent, status, tools, first }) => [agent, status, tools.join(), first]),
    reached.length,
    reached[0]
  );
  const one = ["s-1", 200, "Bash", "rules\ngo"];
  const want = [
    "200 data: one",
    '429 {"type":"',
    "200 data: one",
    "200 data: one",
    "200 data: one",
    [one, ["s-1", 429, "Bash", "rules\ngo"], ["s-2", 200, "web_search", "go"], one],
    4,
    "/gateway/v1/messages key true",
  ];
  await Promise.all([route.stop(true), model.stop(true)]);
  if (!Bun.deepEquals(got, want))
    throw new Error(`got ${JSON.stringify(got)}\nwant ${JSON.stringify(want)}`);
  console.log("ok self-test");
}

if (import.meta.main) {
  const [verb, ...words] = process.argv.slice(2);
  if (verb === "serve" && words.length === 2) serve(Number(words[0]), words[1] ?? "");
  else if (verb === "answer" && words.length === 3)
    await order("answer", { status: words[0], agent: words[2] });
  else if (verb === "requests" && words.length === 1)
    console.log(JSON.stringify(await order("requests")));
  else if (verb === "--self-test") await selfTest();
  else {
    console.error(usage);
    process.exit(2);
  }
}
