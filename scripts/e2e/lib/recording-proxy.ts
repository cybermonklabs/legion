// scripts/e2e/lib/recording-proxy.ts: a local reverse proxy in front of a model provider that keeps
// every request and response body, for a live proof that must show what reached the model (the
// answer loop's rig, scripts/e2e/answer-loop.sh: the requests a resumed agent sends, the reasoning
// and cache marks the daemon's loop sends, the usage a cost line is recomputed from).
//
//   bun scripts/e2e/lib/recording-proxy.ts --port <port> --upstream <url> --record <file.jsonl>
//     [--hold-dir <dir>] [--stand-in-dir <dir>] [--api-key-as-bearer]
//
// It prints `recording-proxy listening on 127.0.0.1:<port>` once it serves (--port 0 picks a free
// port and prints it), and forwards every request to --upstream with the path and query it came
// with, streaming the answer back as it arrives. A caller names itself by a path prefix,
// `/tag/<label>`, which the proxy strips before forwarding: a base URL of
// `http://127.0.0.1:<port>/tag/daemon` reaches `<upstream>/v1/messages` as `daemon`. A path without
// the prefix is recorded under the label `-`.
//
// Each exchange, once its answer has ended, is one JSON line appended to --record: its sequence
// number, label, method, path, query, the request's and response's headers, both bodies (a JSON
// body parsed, any other kept as text, a streamed answer as the text it streamed), status, how it
// was answered (`forwarded` or `stand-in`) and its duration. The credential headers (x-api-key,
// authorization, proxy-authorization, cookie, set-cookie) are recorded as `<redacted>`: the key
// reaches the upstream and never the record.
// At the start of each exchange, before reading the request or holding it, the proxy appends its
// per-label ordinal to <record>.<label>.started. A reader can wait for every started ordinal to
// have a record, even when the client acts on a streamed tool call before the response ends.
//
// --api-key-as-bearer is for one route alone: answer-loop.sh's `gateway` with
// LEGION_E2E_MODEL_GATEWAY_TOKEN_COMMAND, whose gateway reads the caller's token from
// `Authorization: Bearer <token>` and not from `x-api-key`. Every client of that run keys an
// Anthropic call with `x-api-key` and cannot be told otherwise — Oh My Pi's anthropic provider
// sends the profile's `apiKey` there, Claude Code's `apiKeyHelper` likewise, and the daemon's
// answer loop sets `X-Api-Key` for agentloop.AnthropicMessages
// (packages/envoy/agentloop/transport.go) — so the one hop they share translates: with the flag, a
// forwarded request's `x-api-key` is dropped and its value sent as `Authorization: Bearer <value>`
// instead. Without the flag the headers go upstream as they arrived. The record keeps both headers
// `<redacted>` either way.
//
// Two controls, each a file named for a label, let a proof time a step against a model call:
//   --hold-dir   while <dir>/<label> exists, a request of that label whose ordinal (1 for the
//                label's first request of the proxy's life, 2 for its second, …) is above the
//                number the file holds (empty: 0) waits before it is forwarded, and its ordinal is
//                appended to <dir>/<label>.held as it starts waiting. Writing a larger number lets
//                that many through; removing the file lets every one through. A proof stops the
//                loop between two model calls this way (an operator resume, or a daemon killed,
//                after a tool call and before the reply);
//   --stand-in-dir  when <dir>/<label>.json exists, a request of that label is answered with that
//                file's Messages response instead of being forwarded, as a server-sent stream when
//                the request asks for one: the one model step a proof cannot get from a real model
//                (a reply not in the loop's form).
import { appendFileSync, readFileSync } from "node:fs";
import { join } from "node:path";

export interface ProxyOptions {
  port: number;
  upstream: string;
  record: string;
  holdDir?: string;
  standInDir?: string;
  /** Send a request's `x-api-key` upstream as `Authorization: Bearer <key>` instead. */
  apiKeyAsBearer?: boolean;
  /** Called with each entry once it is appended to the record. */
  onRecord?: (entry: Record<string, unknown>) => void;
  /** Called when a request starts waiting on its hold file. */
  onHold?: (label: string) => void;
}

const redactedHeaders: Record<string, true> = {
  "x-api-key": true,
  authorization: true,
  "proxy-authorization": true,
  cookie: true,
  "set-cookie": true,
};
/** Request headers a forward drops: the hop's own, and the encoding, so the answer arrives as text
 * the record can keep. */
const droppedRequestHeaders: Record<string, true> = {
  host: true,
  connection: true,
  "content-length": true,
  "accept-encoding": true,
  "transfer-encoding": true,
};
/** Response headers the client is not handed: fetch already decoded the body and set its length. */
const droppedResponseHeaders: Record<string, true> = {
  "content-encoding": true,
  "content-length": true,
  "transfer-encoding": true,
};
const labelPattern = /^\/tag\/([A-Za-z0-9._-]+)(\/.*)?$/;

/** The label a request names by its `/tag/<label>` prefix, and the path left once it is cut. */
function splitLabel(pathname: string): { label: string; path: string } {
  const match = labelPattern.exec(pathname);
  if (!match) return { label: "-", path: pathname };
  return { label: match[1] ?? "-", path: match[2] ?? "/" };
}

/** The headers as the record keeps them: lowercased names, each credential `<redacted>`. */
function recordedHeaders(headers: Headers): Record<string, string> {
  const out: Record<string, string> = {};
  headers.forEach((value, name) => {
    out[name] = redactedHeaders[name.toLowerCase()] ? "<redacted>" : value;
  });
  return out;
}

/** A body as the record keeps it: parsed when it is JSON, else the text itself. */
function recordedBody(text: string): unknown {
  if (text === "") return null;
  try {
    return JSON.parse(text);
  } catch {
    return text;
  }
}

/** A stand-in answer: a Messages response the proof writes itself. */
export interface StandInMessage {
  content?: { type?: string; text?: string; input?: unknown; [key: string]: unknown }[];
  usage?: { output_tokens?: number };
  stop_reason?: string;
  delay_ms?: number;
  [key: string]: unknown;
}

/** A Messages response as the server-sent events Anthropic streams it in, for a stand-in answer to a
 * request that asked for a stream: each content block's text or JSON whole in one delta. */
export function messageAsEvents(message: StandInMessage): string {
  const content = message.content ?? [];
  const usage = message.usage ?? {};
  const events: [string, unknown][] = [
    ["message_start", { type: "message_start", message: { ...message, content: [] } }],
  ];
  content.forEach((block, index) => {
    if (block.type === "text") {
      events.push([
        "content_block_start",
        { type: "content_block_start", index, content_block: { type: "text", text: "" } },
      ]);
      events.push([
        "content_block_delta",
        {
          type: "content_block_delta",
          index,
          delta: { type: "text_delta", text: block.text ?? "" },
        },
      ]);
    } else if (block.type === "tool_use") {
      events.push([
        "content_block_start",
        {
          type: "content_block_start",
          index,
          content_block: { type: "tool_use", id: block.id, name: block.name, input: {} },
        },
      ]);
      events.push([
        "content_block_delta",
        {
          type: "content_block_delta",
          index,
          delta: {
            type: "input_json_delta",
            partial_json: block.partial_input ?? JSON.stringify(block.input ?? {}),
          },
        },
      ]);
    } else {
      events.push([
        "content_block_start",
        { type: "content_block_start", index, content_block: block },
      ]);
    }
    events.push(["content_block_stop", { type: "content_block_stop", index }]);
  });
  events.push([
    "message_delta",
    {
      type: "message_delta",
      delta: { stop_reason: message.stop_reason ?? "end_turn", stop_sequence: null },
      usage: { output_tokens: usage.output_tokens ?? 0 },
    },
  ]);
  events.push(["message_stop", { type: "message_stop" }]);
  return events
    .map(([event, data]) => `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`)
    .join("");
}

/** Holds a request of `label` while its hold file exists and names an ordinal below `ordinal`. */
async function waitWhileHeld(
  options: ProxyOptions,
  label: string,
  ordinal: number
): Promise<boolean> {
  if (!options.holdDir) return false;
  const file = join(options.holdDir, label);
  // A file removed between two reads lets the request through: the read throws, and that is release.
  const holding = () => {
    try {
      return ordinal > Number(readFileSync(file, "utf8").trim() || "0");
    } catch {
      return false;
    }
  };
  if (!holding()) return false;
  appendFileSync(`${file}.held`, `${ordinal}\n`);
  options.onHold?.(label);
  while (holding()) await Bun.sleep(200);
  return true;
}

/** Reads a stand-in response. A missing or removed file leaves the request to the provider. */
function readStandIn(file: string): string | undefined {
  try {
    return readFileSync(file, "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
    return undefined;
  }
}

export function startProxy(options: ProxyOptions) {
  let seq = 0;
  const ordinals = new Map<string, number>();
  const upstream = options.upstream.replace(/\/+$/, "");
  const write = (entry: Record<string, unknown>) => {
    appendFileSync(options.record, `${JSON.stringify(entry)}\n`);
    options.onRecord?.(entry);
  };
  return Bun.serve({
    hostname: "127.0.0.1",
    port: options.port,
    // A model call may run for minutes before its first byte; the proxy never times one out.
    idleTimeout: 0,
    async fetch(request) {
      const started = Date.now();
      const url = new URL(request.url);
      const { label, path } = splitLabel(url.pathname);
      const number = ++seq;
      const ordinal = (ordinals.get(label) ?? 0) + 1;
      ordinals.set(label, ordinal);
      appendFileSync(`${options.record}.${label}.started`, `${ordinal}\n`);
      const requestText = await request.text();
      const base = {
        seq: number,
        at: new Date(started).toISOString(),
        label,
        ordinal,
        method: request.method,
        path,
        query: url.search,
        request_headers: recordedHeaders(request.headers),
        request_body: recordedBody(requestText),
      };
      const held = await waitWhileHeld(options, label, ordinal);
      const standIn = options.standInDir ? join(options.standInDir, `${label}.json`) : undefined;
      if (standIn && path === "/v1/messages" && request.method === "POST") {
        const asked = base.request_body;
        // A daemon web search must reach the real provider, not the host-tool fixture.
        const search =
          asked !== null &&
          typeof asked === "object" &&
          "tools" in asked &&
          Array.isArray(asked.tools) &&
          asked.tools.some((tool) => tool?.type === "web_search_20250305");
        const standInText = search ? undefined : readStandIn(standIn);
        if (standInText !== undefined) {
          const { delay_ms, ...message }: StandInMessage = JSON.parse(standInText);
          if (delay_ms) await Bun.sleep(delay_ms);
          const streamed =
            asked !== null &&
            typeof asked === "object" &&
            "stream" in asked &&
            asked.stream === true;
          const text = streamed ? messageAsEvents(message) : JSON.stringify(message);
          const contentType = streamed ? "text/event-stream" : "application/json";
          write({
            ...base,
            held,
            mode: "stand-in",
            status: 200,
            response_headers: { "content-type": contentType },
            response_body: recordedBody(text),
            duration_ms: Date.now() - started,
          });
          return new Response(text, { headers: { "content-type": contentType } });
        }
      }
      const headers = new Headers();
      request.headers.forEach((value, name) => {
        if (!droppedRequestHeaders[name.toLowerCase()]) headers.set(name, value);
      });
      headers.set("accept-encoding", "identity");
      if (options.apiKeyAsBearer) {
        const apiKey = headers.get("x-api-key");
        if (apiKey !== null) {
          headers.delete("x-api-key");
          headers.set("authorization", `Bearer ${apiKey}`);
        }
      }
      let response: Response;
      try {
        response = await fetch(`${upstream}${path}${url.search}`, {
          method: request.method,
          headers,
          body: requestText === "" ? null : requestText,
          redirect: "manual",
        });
      } catch (error) {
        const reason = error instanceof Error ? error.message : String(error);
        write({
          ...base,
          held,
          mode: "forwarded",
          status: 502,
          error: reason,
          duration_ms: Date.now() - started,
        });
        return new Response(
          JSON.stringify({ error: `recording-proxy: upstream unreachable: ${reason}` }),
          {
            status: 502,
            headers: { "content-type": "application/json" },
          }
        );
      }
      const responseHeaders = new Headers();
      response.headers.forEach((value, name) => {
        if (!droppedResponseHeaders[name.toLowerCase()]) responseHeaders.set(name, value);
      });
      const finish = (text: string, error?: string) =>
        write({
          ...base,
          held,
          mode: "forwarded",
          status: response.status,
          response_headers: recordedHeaders(response.headers),
          response_body: recordedBody(text),
          ...(error ? { error } : {}),
          duration_ms: Date.now() - started,
        });
      if (!response.body) {
        finish("");
        return new Response(null, { status: response.status, headers: responseHeaders });
      }
      const [toClient, toRecord] = response.body.tee();
      // The client need not wait for the recording. Keep partial text for a read failure,
      // but do not retry a failed write or print its error, which might contain request data.
      const recordStream = async () => {
        const decoder = new TextDecoder();
        let text = "";
        try {
          for await (const chunk of toRecord) text += decoder.decode(chunk, { stream: true });
        } catch (error) {
          finish(text, error instanceof Error ? error.message : String(error));
          return;
        }
        finish(text + decoder.decode());
      };
      recordStream().catch(() => {
        console.error(`recording-proxy: could not record ${label} exchange ${number}`);
      });
      return new Response(toClient, { status: response.status, headers: responseHeaders });
    },
  });
}

function parseArgs(argv: string[]): ProxyOptions | string {
  const values: Record<string, string> = {};
  // Every argument but --api-key-as-bearer, which stands alone, takes the value after it.
  const flags: Record<string, true> = { "api-key-as-bearer": true };
  for (let i = 0; i < argv.length; ) {
    const name = argv[i];
    if (!name?.startsWith("--")) return `bad argument ${name ?? ""}`;
    const key = name.slice(2);
    if (flags[key]) {
      values[key] = "yes";
      i += 1;
      continue;
    }
    const value = argv[i + 1];
    if (value === undefined) return `bad argument ${name}`;
    values[key] = value;
    i += 2;
  }
  const known: Record<string, true> = {
    port: true,
    upstream: true,
    record: true,
    "hold-dir": true,
    "stand-in-dir": true,
    ...flags,
  };
  for (const name of Object.keys(values)) if (!known[name]) return `unknown argument --${name}`;
  const port = Number(values.port);
  if (!Number.isInteger(port) || port < 0 || port > 65535) return "--port must be a port number";
  if (!values.upstream?.match(/^https?:\/\//)) return "--upstream must be an http or https URL";
  if (!values.record) return "--record is required";
  const { "hold-dir": holdDir, "stand-in-dir": standInDir } = values;
  return {
    port,
    upstream: values.upstream,
    record: values.record,
    ...(holdDir === undefined ? {} : { holdDir }),
    ...(standInDir === undefined ? {} : { standInDir }),
    apiKeyAsBearer: values["api-key-as-bearer"] !== undefined,
  };
}

if (import.meta.main) {
  const options = parseArgs(process.argv.slice(2));
  if (typeof options === "string") {
    console.error(`recording-proxy: ${options}`);
    console.error(
      "usage: bun scripts/e2e/lib/recording-proxy.ts --port <port> --upstream <url> --record <file.jsonl> [--hold-dir <dir>] [--stand-in-dir <dir>] [--api-key-as-bearer]"
    );
    process.exit(2);
  }
  const server = startProxy(options);
  console.log(`recording-proxy listening on 127.0.0.1:${server.port}`);
}
