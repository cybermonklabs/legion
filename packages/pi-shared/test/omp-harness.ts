import { createHash } from "node:crypto";
import {
  closeSync,
  existsSync,
  mkdirSync,
  openSync,
  readdirSync,
  readFileSync,
  statSync,
  writeSync,
} from "node:fs";
import { cp, mkdir, readdir, readFile, rm, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { deliverSubject, type RelayReply } from "@legion/envoy-client/consumer-delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer";
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer";
import type { DeliveryAnswer } from "@legion/envoy-client/transport";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { readStandinBody } from "@legion/test-fixtures/standin-body";
import { LONGEST_TIMER_MS, settled, span, timeLeft, until } from "@legion/test-fixtures/wait";
import { Terminal } from "@xterm/headless";
import { z } from "zod";
import { linkOmpNatives } from "./omp-natives";
import {
  keepParseCache,
  keptParseCache,
  seedParseCache,
  switchParseCache,
} from "./omp-parse-cache";
import {
  parseSendOrder,
  SEND_ORDER_HEADER,
  SEND_ORDER_LAUNCH_ENV,
  type SendOrder,
} from "./standin-send-order";
import { ompScratch } from "./test-paths";

export interface Request {
  readonly path: string;
  readonly body: Record<string, unknown>;
  readonly sendOrder?: SendOrder;
}

export type Block =
  | { readonly type: "text"; readonly text: string }
  | { readonly type: "tool_use"; readonly name: string; readonly input: Record<string, unknown> };

export type Reply = readonly Block[] | ((request: Request) => readonly Block[]);

export type Cleanup = (() => Promise<void>)[];

function paneEvidence(home: string): string | undefined {
  const { OMP_TEST_EVIDENCE_DIR: kept } = process.env;
  if (kept === undefined || kept === "") return undefined;
  return path.join(kept, path.basename(path.dirname(home)));
}

export async function ompRoot(
  binary: string,
  prefix: string,
  cleanup: Cleanup
): Promise<{
  readonly home: string;
  readonly workspace: string;
  readonly sessions: string;
  readonly root: string;
}> {
  const root = ompScratch(prefix);
  cleanup.push(() => rm(root, { recursive: true, force: true }));
  const home = path.join(root, "home");
  const workspace = path.join(root, "workspace");
  const sessions = path.join(root, "sessions");
  const evidence = paneEvidence(home);
  if (evidence !== undefined) {
    cleanup.push(async () => {
      try {
        await cp(path.join(home, ".omp", "logs"), path.join(evidence, "logs"), { recursive: true });
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
      }
    });
  }
  for (const directory of [path.join(home, ".omp", "agent"), workspace, sessions]) {
    await mkdir(directory, { recursive: true });
  }
  await linkOmpNatives(binary, home);
  const kept = await keptParseCache(binary);
  await seedParseCache(kept, home);
  cleanup.push(() => keepParseCache(kept, home));
  return { root, home, workspace, sessions };
}

export function serveStandin(
  cleanup: Cleanup,
  answer: (
    url: URL,
    body: Record<string, unknown>,
    request: globalThis.Request
  ) => Response | Promise<Response>,
  options?: {
    readonly idleTimeout?: number;
    readonly responseHeaders?: () => Readonly<Record<string, string>>;
  }
): { readonly requests: Request[]; readonly base: string } {
  const requests: Request[] = [];
  const { responseHeaders, ...serveOptions } = options ?? {};
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    ...serveOptions,
    fetch: keyedLayer(async (request: globalThis.Request) => {
      const url = new URL(request.url);
      const sent = request.headers.get(SEND_ORDER_HEADER);
      const sendOrder = sent === null ? undefined : parseSendOrder(sent);
      if (sent !== null && sendOrder === undefined) {
        const error = `the stand-in at ${url.origin} refused ${request.method} ${url.pathname}: its ${SEND_ORDER_HEADER} header ${JSON.stringify(sent)} is no send order`;
        console.error(error);
        return Response.json({ error }, { status: 400 });
      }
      const { body, refusal } = await readStandinBody(request);
      if (refusal !== undefined) return refusal;
      requests.push({
        path: url.pathname,
        body,
        ...(sendOrder === undefined ? {} : { sendOrder }),
      });
      if (responseHeaders === undefined) return answer(url, body, request);
      const response = await answer(url, body, request);
      for (const [name, value] of Object.entries(responseHeaders()))
        response.headers.set(name, value);
      return response;
    }),
  });
  cleanup.push(async () => {
    await server.stop(true);
  });
  return { requests, base: server.url.origin };
}

export const STANDIN_STREAM_ID = "standin-stream";

export function deliveryFor(
  pathname: string,
  body: { readonly session_id?: unknown } | undefined,
  fallbackSessionID: string
): { readonly delivery?: DeliveryAnswer } {
  if (pathname !== "/v1/interests/subscribe") return {};
  const named = typeof body?.session_id === "string" ? body.session_id : fallbackSessionID;
  return {
    delivery: consumerDelivery(named === "" ? fallbackSessionID : named, {
      streamID: STANDIN_STREAM_ID,
    }),
  };
}

export interface RelayConnection {
  request(
    subject: string,
    payload: Uint8Array,
    options?: { readonly timeout: number; readonly headers?: RelayFrameHeaders }
  ): Promise<{ readonly data: Uint8Array }>;
}

export interface RelayFrameHeaders {
  set(name: string, value: string): void;
}

export interface RelayFrame {
  readonly connection: RelayConnection;
  readonly newHeaders: () => RelayFrameHeaders;
  readonly sessionID: string;
  readonly subject: string;
  readonly payload: Uint8Array;
  readonly seq: number;
  readonly storedAt?: string;
  readonly delivered?: number;
  readonly withinMs?: number;
  readonly stopped?: { readonly error?: unknown };
}

export const relayFirstAnswers = {
  received: { takes: true, means: "the frame decoded, so the session took it" },
  progress: {
    takes: false,
    means: "the session holds a frame unwritten, which no frame is answered with first",
  },
  done: {
    takes: false,
    means: "a frame the session could not decode and dropped, when it comes first",
  },
  nak: { takes: false, means: "the session cannot take the frame" },
} as const satisfies Readonly<
  Record<RelayReply, { readonly takes: boolean; readonly means: string }>
>;

export type RelayTake = {
  [Word in keyof typeof relayFirstAnswers]: (typeof relayFirstAnswers)[Word]["takes"] extends true
    ? Word
    : never;
}[keyof typeof relayFirstAnswers];

function relayAnswerMeaning(
  word: string
): { readonly takes: boolean; readonly means: string } | undefined {
  return (
    relayFirstAnswers as Readonly<
      Record<string, { readonly takes: boolean; readonly means: string }>
    >
  )[word];
}

function relayTakes(word: string): word is RelayTake {
  return relayAnswerMeaning(word)?.takes === true;
}

function isRequestTimeout(error: unknown): boolean {
  return error instanceof Error && error.name === "TimeoutError";
}

function isNoResponders(error: unknown): boolean {
  return (
    error instanceof Error && error.cause instanceof Error && error.cause.name === "NoResponders"
  );
}

function relayFrameHeaders(frame: RelayFrame): RelayFrameHeaders {
  const headers = frame.newHeaders();
  headers.set(RelayHeader.subject, frame.subject);
  headers.set(RelayHeader.streamSeq, String(frame.seq));
  headers.set(RelayHeader.streamID, STANDIN_STREAM_ID);
  headers.set(RelayHeader.delivered, String(frame.delivered ?? 1));
  headers.set(RelayHeader.storedAt, frame.storedAt ?? new Date().toISOString());
  return headers;
}

function relayTake(frame: RelayFrame, answered: string): RelayTake {
  if (relayTakes(answered)) return answered;
  const means = relayAnswerMeaning(answered)?.means ?? "a word the relay protocol does not hold";
  throw new Error(
    `${frame.sessionID} answered ${JSON.stringify(answered)} on ${frame.subject}: ${means}, so it took no frame`
  );
}

export async function sendRelayFrame(frame: RelayFrame): Promise<RelayTake> {
  if (frame.withinMs !== undefined) return await sendRelayFrameWithin(frame, frame.withinMs);
  let requested = false;
  let reply: { readonly answered: string } | { readonly error: unknown } | undefined;
  let lastError: unknown;
  const send = () => {
    const left = Math.floor(timeLeft());
    if (left < 1) return;
    const request = frame.connection.request(deliverSubject(frame.sessionID), frame.payload, {
      timeout: left,
      headers: relayFrameHeaders(frame),
    });
    requested = true;
    void request.then(
      (answer) => {
        reply = { answered: new TextDecoder().decode(answer.data) };
      },
      (error: unknown) => {
        reply = { error };
      }
    );
  };
  let taken: { readonly answered: string };
  try {
    taken = await until(`${frame.sessionID} to answer a relay frame on ${frame.subject}`, () => {
      if (frame.stopped?.error !== undefined) throw frame.stopped.error;
      if (reply === undefined) {
        if (!requested) send();
        return undefined;
      }
      if ("answered" in reply) return reply;
      if (isRequestTimeout(reply.error)) return undefined;
      lastError = reply.error;
      reply = undefined;
      requested = false;
      return undefined;
    });
  } catch (error) {
    if (frame.stopped?.error !== undefined && error === frame.stopped.error) throw error;
    const unanswered = "its last send was still unanswered";
    const cause = requested
      ? lastError === undefined
        ? unanswered
        : `${unanswered}, and the one before it met ${String(lastError)}`
      : String(lastError ?? error);
    throw new Error(`${frame.sessionID} took no relay frame on ${frame.subject}: ${cause}`, {
      cause: error,
    });
  }
  return relayTake(frame, taken.answered);
}

async function sendRelayFrameWithin(frame: RelayFrame, within: number): Promise<RelayTake> {
  const deadline = Date.now() + within;
  for (;;) {
    const headers = relayFrameHeaders(frame);
    let answered: string;
    try {
      const reply = await frame.connection.request(deliverSubject(frame.sessionID), frame.payload, {
        timeout: 1_000,
        headers,
      });
      answered = new TextDecoder().decode(reply.data);
    } catch (error) {
      if (frame.stopped?.error !== undefined) throw frame.stopped.error;
      if (Date.now() > deadline) {
        throw new Error(
          `${frame.sessionID} took no relay frame on ${frame.subject} within ` +
            `${within} ms: ${String(error)}`
        );
      }
      await Bun.sleep(100);
      continue;
    }
    return relayTake(frame, answered);
  }
}

export function roleLaneEnvelope(topic: string, summary: string, label: string): string {
  const minted = createHash("sha256").update(label).digest("hex").slice(0, 32);
  return JSON.stringify({
    event_id: `evt-${label}`,
    source: "envoy",
    source_event_id: `source-${label}`,
    topic,
    dedupe_key: `envoy.role.forward.publish.${minted}`,
    issued_at: Date.now(),
    payload_summary: summary,
    trace_id: `trace-${label}`,
  });
}

const StreamNamesPage = z.object({
  total: z.number().optional(),
  streams: z.array(z.string()).nullable().optional(),
  error: z.object({ code: z.number(), description: z.string() }).optional(),
});

const StreamDeleted = z.object({
  success: z.boolean().optional(),
  error: z
    .object({ code: z.number(), err_code: z.number().optional(), description: z.string() })
    .optional(),
});

const STREAM_NOT_FOUND = 10059;

async function serverAnswer(
  connection: RelayConnection,
  subject: string,
  payload: Uint8Array
): Promise<{ readonly data: Uint8Array }> {
  return await settled(
    `the NATS server's answer to ${subject}`,
    connection.request(subject, payload, { timeout: LONGEST_TIMER_MS })
  );
}

async function relayCapturingStreams(connection: RelayConnection): Promise<string[]> {
  const subject = deliverSubject("*");
  const names: string[] = [];
  for (;;) {
    let reply: { readonly data: Uint8Array };
    try {
      reply = await serverAnswer(
        connection,
        "$JS.API.STREAM.NAMES",
        new TextEncoder().encode(JSON.stringify({ subject, offset: names.length }))
      );
    } catch (error) {
      if (names.length === 0 && isNoResponders(error)) {
        return names;
      }
      throw new Error(`list the NATS server's streams on ${subject}: ${String(error)}`);
    }
    const page = StreamNamesPage.parse(JSON.parse(new TextDecoder().decode(reply.data)));
    if (page.error !== undefined) {
      throw new Error(`list the NATS server's streams on ${subject}: ${page.error.description}`);
    }
    const streams = page.streams ?? [];
    names.push(...streams);
    if (streams.length === 0 || names.length >= (page.total ?? 0)) return names;
  }
}

export async function deleteRelayCapturingStreams(
  connection: RelayConnection
): Promise<readonly string[]> {
  const found = await relayCapturingStreams(connection);
  for (const name of found) {
    const reply = await serverAnswer(connection, `$JS.API.STREAM.DELETE.${name}`, new Uint8Array());
    const deleted = StreamDeleted.parse(JSON.parse(new TextDecoder().decode(reply.data)));
    if (deleted.success === true || deleted.error?.err_code === STREAM_NOT_FOUND) continue;
    throw new Error(
      `delete the NATS server's stream ${name}, which captures a relay subject: ${deleted.error?.description ?? "no success in its answer"}`
    );
  }
  const left = await relayCapturingStreams(connection);
  if (left.length > 0) {
    throw new Error(
      `the NATS server still holds streams that capture a relay subject: ${left.join(", ")}`
    );
  }
  return found;
}

export interface StandinProvider {
  readonly provider: string;
  readonly models: readonly string[];
  readonly images?: boolean;
  readonly api?: "openai-completions";
}

export const DEFAULT_STANDIN_PROVIDERS: readonly StandinProvider[] = [
  { provider: "standin", models: ["standin-model"] },
];

export const STANDIN_MODEL_ROLES: readonly string[] = [
  "default",
  "smol",
  "slow",
  "plan",
  "task",
  "commit",
  "tiny",
  "vision",
  "advisor",
];

export function standinModelsYml(
  base: string,
  providers: readonly StandinProvider[] = DEFAULT_STANDIN_PROVIDERS
): string {
  return [
    "providers:",
    ...providers.flatMap(({ provider, models, images, api }) => [
      `  ${provider}:`,
      `    baseUrl: ${base}/${api === "openai-completions" ? "openai" : "anthropic"}`,
      "    auth: apiKey",
      `    api: ${api ?? "anthropic-messages"}`,
      "    apiKey: standin-key",
      "    models:",
      ...models.flatMap((id) => [
        `      - id: ${id}`,
        `        name: Stand-in ${id}`,
        "        reasoning: false",
        `        input: ${images === true ? "[text, image]" : "[text]"}`,
        "        contextWindow: 200000",
        "        maxTokens: 8000",
        "        cost: {input: 0, output: 0, cacheRead: 0, cacheWrite: 0}",
      ]),
    ]),
    "",
  ].join("\n");
}

export async function writeStandinProfile(
  home: string,
  base: string,
  config: readonly string[] = [],
  {
    providers = DEFAULT_STANDIN_PROVIDERS,
    registered = [],
  }: { providers?: readonly StandinProvider[]; registered?: readonly string[] } = {}
): Promise<void> {
  const agent = path.join(home, ".omp", "agent");
  const first = providers[0];
  const firstModel = first?.models[0];
  if (first === undefined || firstModel === undefined) {
    throw new Error("a stand-in profile needs at least one provider with one model");
  }
  const role = `${first.provider}/${firstModel}`;
  await writeFile(path.join(agent, "models.yml"), standinModelsYml(base, providers));
  await writeFile(
    path.join(agent, "config.yml"),
    [
      "enabledModels:",
      ...providers.map(({ provider }) => `  - ${provider}/*`),
      ...registered.map((provider) => `  - ${provider}/*`),
      "disabledProviders: [amazon-bedrock, bedrock-mantle, google, google-vertex, ollama, llama.cpp, lm-studio]",
      "modelRoles:",
      ...STANDIN_MODEL_ROLES.map((name) => `  ${name}: ${role}`),
      ...config,
      "",
    ].join("\n")
  );
}

type RpcReply = {
  readonly promise: Promise<Record<string, unknown>>;
  resolve(value: Record<string, unknown>): void;
  reject(error: unknown): void;
};

export interface Rpc {
  send(command: Record<string, unknown>): void;
  command(command: Record<string, unknown>): Promise<Record<string, unknown>>;
  prompt(message: string): Promise<Record<string, unknown>>;
  end(): Promise<void>;
  readonly closed: Promise<never>;
  readonly exited: Promise<number>;
  readonly pid: number;
}

export function rpcSessionState(data: unknown): { sessionFile?: string; sessionId?: string } {
  const state: { sessionFile?: string; sessionId?: string } = {};
  if (typeof data !== "object" || data === null) return state;
  if ("sessionFile" in data && typeof data.sessionFile === "string")
    state.sessionFile = data.sessionFile;
  if ("sessionId" in data && typeof data.sessionId === "string") state.sessionId = data.sessionId;
  return state;
}

export interface RpcFrameDecoder {
  push(value: unknown): object | undefined;
}

export function spawnRpc(
  binary: string,
  options: {
    readonly extensions: readonly string[];
    readonly home: string;
    readonly workspace: string;
    readonly sessions: string;
    readonly bin?: string;
    readonly skills?: boolean;
    readonly env: Record<string, string>;
    readonly args?: readonly string[];
    readonly onFrame: (frame: object) => void;
    readonly decoder?: RpcFrameDecoder;
  },
  cleanup: Cleanup
): Rpc {
  let nextCommand = 0;
  const pending = new Map<string, RpcReply>();
  const results = new Map<string, RpcReply>();
  const child = Bun.spawn(
    [binary, "--mode", "rpc", ...ompFlags(options), ...(options.args ?? [])],
    {
      cwd: options.workspace,
      env: { ...ompEnv(options), ...options.env },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  cleanup.push(async () => {
    child.kill("SIGKILL");
    await child.exited;
  });

  const evidence = paneEvidence(options.home);
  let kept: number | undefined;
  if (evidence !== undefined) {
    mkdirSync(evidence, { recursive: true });
    kept = openSync(path.join(evidence, `omp-${child.pid}.stderr`), "a");
  }
  const stderr = (async (): Promise<string> => {
    const chunks: Uint8Array[] = [];
    try {
      for await (const chunk of child.stderr) {
        chunks.push(chunk);
        if (kept !== undefined) writeSync(kept, chunk);
      }
    } finally {
      if (kept !== undefined) closeSync(kept);
    }
    return new TextDecoder().decode(Buffer.concat(chunks));
  })();
  const closed = (async (): Promise<never> => {
    const pieces: string[] = [];
    for await (const chunk of child.stdout.pipeThrough(new TextDecoderStream())) {
      let start = 0;
      for (
        let newline = chunk.indexOf("\n");
        newline !== -1;
        newline = chunk.indexOf("\n", start)
      ) {
        pieces.push(chunk.slice(start, newline));
        const line: unknown = JSON.parse(pieces.join(""));
        pieces.length = 0;
        start = newline + 1;
        const frame = options.decoder === undefined ? line : options.decoder.push(line);
        if (typeof frame === "object" && frame !== null) {
          if ("type" in frame && frame.type === "response" && "id" in frame) {
            const reply = pending.get(String(frame.id));
            if (reply !== undefined) {
              pending.delete(String(frame.id));
              if ("success" in frame && frame.success === false) {
                reply.reject(new Error(`omp refused RPC command: ${JSON.stringify(frame)}`));
              } else {
                reply.resolve(frame as Record<string, unknown>);
              }
            }
          }
          if ("type" in frame && frame.type === "prompt_result" && "id" in frame) {
            const result = results.get(String(frame.id));
            if (result !== undefined) {
              results.delete(String(frame.id));
              result.resolve(frame as Record<string, unknown>);
            }
          }
          options.onFrame(frame);
        }
      }
      if (start < chunk.length) pieces.push(chunk.slice(start));
    }
    throw new Error(`omp closed its RPC stream before the step settled:\n${await stderr}`);
  })();
  closed.catch(() => undefined);

  const answer = async (
    command: Record<string, unknown>,
    id: string
  ): Promise<Record<string, unknown>> => {
    const { type } = command;
    const reply = Promise.withResolvers<Record<string, unknown>>();
    pending.set(id, reply);
    child.stdin.write(`${JSON.stringify({ ...command, id })}\n`);
    child.stdin.flush();
    try {
      return await settled(
        `omp to answer ${String(type)} (${id})`,
        Promise.race([reply.promise, closed])
      );
    } finally {
      pending.delete(id);
    }
  };

  return {
    send(command) {
      child.stdin.write(`${JSON.stringify(command)}\n`);
      child.stdin.flush();
    },
    command: (command) => answer(command, `harness-${++nextCommand}`),
    async prompt(message) {
      const id = `harness-${++nextCommand}`;
      const result = Promise.withResolvers<Record<string, unknown>>();
      results.set(id, result);
      try {
        const admitted = await answer({ type: "prompt", message }, id);
        const { data } = admitted;
        if (
          typeof data === "object" &&
          data !== null &&
          "agentInvoked" in data &&
          data.agentInvoked === false
        ) {
          return admitted;
        }
        return await settled(
          `omp to report the result of its prompt (${id})`,
          Promise.race([result.promise, closed])
        );
      } finally {
        results.delete(id);
      }
    },
    async end() {
      child.stdin.end();
      await child.exited;
    },
    closed,
    exited: child.exited,
    pid: child.pid,
  };
}

function ompFlags(options: {
  readonly extensions: readonly string[];
  readonly workspace: string;
  readonly sessions: string;
  readonly skills?: boolean;
}): string[] {
  return [
    "--no-extensions",
    ...options.extensions.flatMap((file) => ["-e", file]),
    ...(options.skills === true ? [] : ["--no-skills"]),
    "--no-rules",
    "--no-lsp",
    "--no-title",
    "--session-dir",
    options.sessions,
    "--cwd",
    options.workspace,
  ];
}

const OMP_POOL_THREADS = "4";

function ompEnv(options: { readonly home: string; readonly bin?: string }): Record<string, string> {
  return {
    ...bunCacheOff,
    HOME: options.home,
    PATH: [options.bin, "/usr/local/bin:/usr/bin:/bin"].filter(Boolean).join(":"),
    TOKIO_WORKER_THREADS: OMP_POOL_THREADS,
    RAYON_NUM_THREADS: OMP_POOL_THREADS,
    PI_WALK_WORKERS: OMP_POOL_THREADS,
    UV_THREADPOOL_SIZE: OMP_POOL_THREADS,
  };
}

export function bunOptionsPath(file: string): string {
  if (/\s/.test(file)) throw new Error(`BUN_OPTIONS cannot carry the preload's path ${file}`);
  return file;
}

async function transcripts(sessions: string): Promise<string[]> {
  return (await readdir(sessions, { recursive: true }))
    .filter((file) => file.endsWith(".jsonl"))
    .sort()
    .map((file) => path.join(sessions, file));
}

export async function resumeId(sessions: string): Promise<string> {
  const newest = (await transcripts(sessions)).at(-1);
  if (newest === undefined) throw new Error(`no transcript to resume under ${sessions}`);
  const named = /^[^_]+_(.+)\.jsonl$/.exec(path.basename(newest));
  if (named?.[1] === undefined) throw new Error(`cannot read a session id from ${newest}`);
  return named[1];
}

export interface Interactive {
  screen(): string;
  write(data: string): void;
  readonly exited: Promise<number>;
}

export function spawnInteractive(
  binary: string,
  options: {
    readonly extensions: readonly string[];
    readonly home: string;
    readonly workspace: string;
    readonly sessions: string;
    readonly bin?: string;
    readonly env: Record<string, string>;
    readonly args: readonly string[];
    readonly cols?: number;
    readonly rows?: number;
  },
  cleanup: Cleanup
): Interactive {
  const { cols = 120, rows = 40 } = options;
  const emulator = new Terminal({ cols, rows, allowProposedApi: true });
  const terminal = new Bun.Terminal({
    cols,
    rows,
    data(_terminal, data) {
      emulator.write(data);
    },
  });
  const child = Bun.spawn([binary, ...ompFlags(options), ...options.args], {
    cwd: options.workspace,
    env: { ...ompEnv(options), TERM: "xterm-256color", OMP_SKIP_SETUP: "1", ...options.env },
    terminal,
  });
  cleanup.push(async () => {
    child.kill("SIGKILL");
    await child.exited;
    terminal.close();
    emulator.dispose();
  });

  return {
    screen() {
      const buffer = emulator.buffer.active;
      const lines: string[] = [];
      for (let row = 0; row < buffer.length; row++) {
        lines.push(buffer.getLine(row)?.translateToString(true) ?? "");
      }
      return lines.join("\n").replace(/\n+$/, "");
    },
    write(data) {
      terminal.write(data);
    },
    exited: child.exited.then(
      (code) => new Promise<number>((resolve) => emulator.write("", () => resolve(code)))
    ),
  };
}

export function messageStream(blocks: readonly Block[], id: string, inputTokens = 5): string {
  const events: [string, unknown][] = [
    [
      "message_start",
      {
        type: "message_start",
        message: {
          id,
          type: "message",
          role: "assistant",
          model: "standin-model",
          content: [],
          stop_reason: null,
          stop_sequence: null,
          usage: { input_tokens: inputTokens, output_tokens: 1 },
        },
      },
    ],
  ];
  blocks.forEach((block, index) => {
    if (block.type === "text") {
      events.push([
        "content_block_start",
        { type: "content_block_start", index, content_block: { type: "text", text: "" } },
      ]);
      events.push([
        "content_block_delta",
        { type: "content_block_delta", index, delta: { type: "text_delta", text: block.text } },
      ]);
    } else {
      events.push([
        "content_block_start",
        {
          type: "content_block_start",
          index,
          content_block: {
            type: "tool_use",
            id: `toolu_${id}_${index}`,
            name: block.name,
            input: {},
          },
        },
      ]);
      events.push([
        "content_block_delta",
        {
          type: "content_block_delta",
          index,
          delta: { type: "input_json_delta", partial_json: JSON.stringify(block.input) },
        },
      ]);
    }
    events.push(["content_block_stop", { type: "content_block_stop", index }]);
  });
  const stopReason = blocks.some((block) => block.type === "tool_use") ? "tool_use" : "end_turn";
  events.push([
    "message_delta",
    {
      type: "message_delta",
      delta: { stop_reason: stopReason, stop_sequence: null },
      usage: { output_tokens: 1 },
    },
  ]);
  events.push(["message_stop", { type: "message_stop" }]);
  return events.map(([name, data]) => `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`).join("");
}

export interface Refusal {
  readonly category?: string;
  readonly explanation?: string;
  readonly text?: string;
}

export function refusalStream(id: string, refusal: Refusal = {}): string {
  const { category = "cyber", explanation = "Declined", text } = refusal;
  const events: [string, unknown][] = [
    [
      "message_start",
      {
        type: "message_start",
        message: {
          id,
          type: "message",
          role: "assistant",
          model: "standin-model",
          content: [],
          stop_reason: null,
          stop_sequence: null,
          usage: { input_tokens: 5, output_tokens: 1 },
        },
      },
    ],
  ];
  if (text !== undefined) {
    events.push([
      "content_block_start",
      { type: "content_block_start", index: 0, content_block: { type: "text", text: "" } },
    ]);
    events.push([
      "content_block_delta",
      { type: "content_block_delta", index: 0, delta: { type: "text_delta", text } },
    ]);
    events.push(["content_block_stop", { type: "content_block_stop", index: 0 }]);
  }
  events.push([
    "message_delta",
    {
      type: "message_delta",
      delta: {
        stop_reason: "refusal",
        stop_sequence: null,
        stop_details: { type: "refusal", category, explanation },
      },
      usage: { output_tokens: 1 },
    },
  ]);
  events.push(["message_stop", { type: "message_stop" }]);
  return events.map(([name, data]) => `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`).join("");
}

const DATE_CWD_REMINDER = /^<system-reminder>\nToday: [^\n]*\n<\/system-reminder>(\n\n?|$)/;

function withoutDateCwdReminder(message: unknown): unknown {
  if (typeof message !== "object" || message === null || !("content" in message)) return message;
  const { content } = message;
  if (typeof content === "string") {
    const rest = content.replace(DATE_CWD_REMINDER, "");
    if (rest === content) return message;
    return rest === "" ? undefined : { ...message, content: rest };
  }
  if (!Array.isArray(content)) return message;
  const [first, ...others] = content;
  if (typeof first !== "object" || first === null || !("text" in first)) return message;
  if (typeof first.text !== "string") return message;
  const rest = first.text.replace(DATE_CWD_REMINDER, "");
  if (rest === first.text) return message;
  const kept = rest === "" ? others : [{ ...first, text: rest }, ...others];
  return kept.length === 0 ? undefined : { ...message, content: kept };
}

export function ownMessages(body: Record<string, unknown>): unknown[] {
  const { messages: listed } = body;
  const messages: unknown[] = Array.isArray(listed) ? listed : [];
  return messages.map(withoutDateCwdReminder).filter((message) => message !== undefined);
}

export function newestMessage(body: Record<string, unknown>): string {
  return JSON.stringify(ownMessages(body).at(-1) ?? null);
}

export function isSelfCheck(request: Request): boolean {
  return newestMessage(request.body).includes("<btw>");
}

export interface ToolResult {
  readonly tool_use_id: string;
  readonly is_error: boolean;
  readonly text: string;
}

export function toolResultsIn(request: Request): ToolResult[] {
  const { messages: listed } = request.body;
  const messages: unknown[] = Array.isArray(listed) ? listed : [];
  return messages.flatMap((message) => {
    if (typeof message !== "object" || message === null) return [];
    if (!("role" in message) || message.role !== "user") return [];
    if (!("content" in message) || !Array.isArray(message.content)) return [];
    return message.content.flatMap((block: unknown) => {
      if (typeof block !== "object" || block === null) return [];
      if (!("type" in block) || block.type !== "tool_result") return [];
      if (!("tool_use_id" in block) || typeof block.tool_use_id !== "string") return [];
      const content = "content" in block ? block.content : undefined;
      const text =
        typeof content === "string"
          ? content
          : (Array.isArray(content) ? content : [])
              .map((part: unknown) =>
                typeof part === "object" &&
                part !== null &&
                "type" in part &&
                part.type === "text" &&
                "text" in part &&
                typeof part.text === "string"
                  ? part.text
                  : ""
              )
              .join("");
      return [
        {
          tool_use_id: block.tool_use_id,
          is_error: "is_error" in block && block.is_error === true,
          text,
        },
      ];
    });
  });
}

export function call(name: string, input: Record<string, unknown>): Block {
  return { type: "tool_use", name, input: { i: "Running the case's step", ...input } };
}

export function isSummarization(request: Request): boolean {
  const { system } = request.body;
  return JSON.stringify(system ?? null).includes(
    "Summarize user–AI coding-assistant conversations"
  );
}

export function systemText(request: Request): string {
  const { system } = request.body;
  if (typeof system === "string") return system;
  if (!Array.isArray(system)) return "";
  return system
    .map((block: unknown) =>
      typeof block === "object" &&
      block !== null &&
      "text" in block &&
      typeof block.text === "string"
        ? block.text
        : ""
    )
    .join("\n");
}

function markdownFiles(directory: string): string[] {
  if (!existsSync(directory)) throw new Error(`${directory} does not exist`);
  const files = readdirSync(directory, { recursive: true, encoding: "utf8" })
    .filter((name) => name.endsWith(".md"))
    .map((name) => path.join(directory, name))
    .filter((file) => statSync(file).isFile());
  if (files.length === 0) throw new Error(`${directory} holds no *.md file`);
  return files;
}

export function isRequestOf(
  agentFile: string,
  directories: { readonly agents: string; readonly roles: string } = {
    agents: path.resolve(import.meta.dir, "../../pi-legion/agents"),
    roles: path.resolve(import.meta.dir, "../../daemon/internal/prompts/roles"),
  }
): (request: Request) => boolean {
  const text = readFileSync(agentFile, "utf8");
  const frontmatter = /^---\n[\s\S]*?\n---\n/.exec(text);
  if (frontmatter === null) throw new Error(`${agentFile} has no frontmatter`);
  const name = path.basename(agentFile);
  const others = [
    ...markdownFiles(directories.agents).filter((file) => path.basename(file) !== name),
    ...markdownFiles(directories.roles),
  ].map((file) => readFileSync(file, "utf8"));
  const mark = text
    .slice(frontmatter[0].length)
    .split("\n")
    .map((line) => line.trim())
    .find(
      (line) =>
        line !== "" && !line.startsWith("#") && !others.some((other) => other.includes(line))
    );
  if (mark === undefined) {
    throw new Error(
      `${agentFile} has no body line that is not a heading and that no other agent definition or role prompt holds`
    );
  }
  return (request) => systemText(request).includes(mark);
}

export interface OmpNatsRun {
  readonly binary: string;
  readonly nats: string;
}

export interface OmpNatsGuard {
  readonly skip: boolean;
  readonly onActions: boolean;
  readonly setup: () => OmpNatsRun;
}

export function ompNatsGuard(): OmpNatsGuard {
  const { LEGION_TEST_OMP: binary, LEGION_TEST_NATS_URL: nats, GITHUB_ACTIONS } = process.env;
  const onActions = GITHUB_ACTIONS === "true";
  return {
    skip: (binary === undefined || nats === undefined) && !onActions,
    onActions,
    setup: () => {
      if (binary === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
      if (nats === undefined) throw new Error("LEGION_TEST_NATS_URL is unset on GitHub Actions");
      return { binary, nats };
    },
  };
}

export type PaneStep = (requests: readonly Request[]) => Promise<void>;

export interface PaneTranscriptStorage {
  readonly config: readonly string[];
  list(sessions: string): Promise<readonly string[]>;
  read(file: string): Promise<string>;
  write(file: string, text: string): Promise<void>;
}

export interface LegionPaneLife {
  readonly env?: Readonly<Record<string, string>>;
  readonly beforePrompts?: (rpc: Rpc) => Promise<void>;
  readonly whileUp?: (rpc: Rpc) => Promise<void>;
  readonly binary?: string;
  readonly killAfterCallback?: boolean;
  readonly protocolV2?: { readonly decoder: () => RpcFrameDecoder };
}

export interface LegionPaneOptions {
  readonly name: string;
  readonly nats: string;
  readonly role: string;
  readonly tree: string;
  readonly issue: string;
  readonly prompt: string | readonly (string | PaneStep)[];
  readonly legion?: boolean;
  readonly controller?: boolean;
  readonly dispatch?: boolean;
  readonly env?: Readonly<Record<string, string>>;
  readonly args?: readonly string[];
  readonly extensions?: readonly string[];
  readonly extensionsAfter?: readonly string[];
  readonly entries?: { readonly envoy: string; readonly legion: string };
  readonly storage?: PaneTranscriptStorage;
  readonly beforePrompts?: (rpc: Rpc) => Promise<void>;
  readonly config?: readonly string[];
  readonly providers?: readonly StandinProvider[];
  readonly answer?: (
    url: URL,
    body: Record<string, unknown>
  ) => Response | Promise<Response> | undefined;
  readonly responseHeaders?: () => Readonly<Record<string, string>>;
  readonly standinIdleTimeout?: number;
  readonly prepare?: (paths: {
    readonly root: string;
    readonly home: string;
    readonly sessions: string;
    readonly workspace: string;
    readonly bin: string;
    readonly state: string;
  }) => Promise<void>;
  readonly settledWhen?: {
    readonly what: string;
    readonly done: (pane: LegionPaneProgress) => boolean;
    readonly quiet?: { readonly ms: number; readonly why: string };
  };
  readonly selfCheck?: string;
  readonly skills?: boolean;
  readonly onFrame?: (frame: object) => void;
  readonly whileUp?: (rpc: Rpc) => Promise<void>;
}

export type LegionPaneProgress = Pick<LegionPane, "requests" | "turns" | "selfChecks">;

export interface TranscriptRecord {
  readonly at: number;
  readonly data: unknown;
}

function customEntriesIn(
  entries: readonly unknown[],
  customType: string
): Readonly<Record<string, unknown>>[] {
  return entries.filter(
    (entry): entry is Readonly<Record<string, unknown>> =>
      typeof entry === "object" &&
      entry !== null &&
      "customType" in entry &&
      entry.customType === customType
  );
}

export function transcriptRecordsIn(
  entries: readonly unknown[],
  customType: string
): TranscriptRecord[] {
  return customEntriesIn(entries, customType).map((entry) => {
    const { timestamp, data } = entry;
    const at = Date.parse(String(timestamp));
    if (!Number.isFinite(at)) {
      throw new Error(`a ${customType} entry carries no timestamp: ${JSON.stringify(entry)}`);
    }
    return { at, data };
  });
}

export interface LegionPane {
  readonly requests: Request[];
  readonly turns: () => Request[];
  readonly selfChecks: () => Request[];
  readonly toolResults: () => ToolResult[];
  readonly transcript: () => Promise<unknown[]>;
  readonly transcriptEntries: (customType: string) => Promise<unknown[]>;
  readonly transcriptRecords: (customType: string) => Promise<TranscriptRecord[]>;
  readonly resume: (
    replies: readonly Reply[],
    prompt: string | readonly (string | PaneStep)[],
    life?: LegionPaneLife
  ) => Promise<void>;
  readonly workspace: string;
  readonly root: string;
  readonly home: string;
  readonly sessions: string;
  readonly storage: PaneTranscriptStorage;
  readonly session: () => Promise<{ readonly file: string; readonly id: string }>;
}

export async function runLegionPane(
  binary: string,
  replies: readonly Reply[],
  options: LegionPaneOptions,
  cleanup: Cleanup
): Promise<LegionPane> {
  const { name, role, tree, issue } = options;
  const claimToken = `legion-${name}-${issue.toLowerCase()}-${role}`;
  const bootToken = fixtureSecret("boot");
  const claimSecret = fixtureSecret("claim");
  const dispatchToken = fixtureSecret("dsp");
  const registered: Record<string, unknown> = JSON.parse(
    await readFile(
      path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/register.json"),
      "utf8"
    )
  );
  const { root, home, workspace, sessions } = await ompRoot(binary, `legion-${name}-`, cleanup);
  const state = path.join(root, "state");
  const bin = path.join(root, "bin");
  await mkdir(bin, { recursive: true });
  await mkdir(state, { recursive: true, mode: 0o700 });
  await options.prepare?.({ root, home, workspace, sessions, bin, state });
  const storage: PaneTranscriptStorage = options.storage ?? {
    config: [],
    list: transcripts,
    read: (file) => readFile(file, "utf8"),
    write: (file, text) => writeFile(file, text),
  };
  let nativesOf = binary;
  cleanup.push(async () => {
    if (nativesOf === binary) return;
    await switchParseCache(await keptParseCache(nativesOf), await keptParseCache(binary), home);
  });
  let sessionFile: string | undefined;
  let sessionID: string | undefined;
  const session = async (): Promise<{ file: string; id: string }> => {
    if (sessionFile === undefined) throw new Error("the real host supplied no sessionFile");
    if (sessionID === undefined) throw new Error("the real host supplied no sessionId");
    return { file: sessionFile, id: sessionID };
  };

  const scripted: Reply[] = [...replies];
  let answered = 0;
  let selfChecks = 0;
  let grants = 0;
  const answerStandin = (url: URL, body: Record<string, unknown>): Response | Promise<Response> => {
    const own = options.answer?.(url, body);
    if (own !== undefined) return own;
    if (url.pathname === "/anthropic/v1/messages") {
      const request: Request = { path: url.pathname, body };
      if (isSelfCheck(request)) {
        selfChecks += 1;
        const verdict = options.selfCheck ?? "PROCEEDING";
        return new Response(messageStream([{ type: "text", text: verdict }], `btw_${selfChecks}`), {
          headers: { "content-type": "text/event-stream" },
        });
      }
      const reply = scripted[answered];
      answered += 1;
      if (reply === undefined) {
        return Response.json(
          {
            type: "error",
            error: { type: "invalid_request_error", message: "no reply scripted" },
          },
          { status: 400 }
        );
      }
      const blocks = typeof reply === "function" ? reply(request) : reply;
      return new Response(messageStream(blocks, `msg_${answered}`), {
        headers: { "content-type": "text/event-stream" },
      });
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === "/legion/v1/claims/register") {
      return Response.json({
        ...registered,
        claimToken,
        tree,
        issue,
        role,
        generation: 1,
        secret: claimSecret,
      });
    }
    if (url.pathname === "/legion/v1/claims/ready") return new Response(null, { status: 204 });
    if (url.pathname === "/legion/v1/grants") {
      grants += 1;
      return Response.json({
        grantId: `${name}-grant-${grants}`,
        expiresAt: "2099-01-01T00:00:00Z",
      });
    }
    if (url.pathname.startsWith("/legion/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    if (!url.pathname.startsWith("/v1/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    const { session_id: named } = body;
    const sessionID = typeof named === "string" ? named : "";
    return Response.json({
      session_id: sessionID,
      machine_id: `${name}-machine`,
      dir: workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, sessionID),
    });
  };
  const { requests, base } = serveStandin(cleanup, answerStandin, {
    ...(options.standinIdleTimeout === undefined
      ? {}
      : { idleTimeout: options.standinIdleTimeout }),
    ...(options.responseHeaders === undefined ? {} : { responseHeaders: options.responseHeaders }),
  });
  const turnRequests = (): Request[] =>
    requests.filter(
      (request) => request.path === "/anthropic/v1/messages" && !isSelfCheck(request)
    );
  const selfCheckRequests = (): Request[] =>
    requests.filter((request) => request.path === "/anthropic/v1/messages" && isSelfCheck(request));
  const progress: LegionPaneProgress = {
    requests,
    turns: turnRequests,
    selfChecks: selfCheckRequests,
  };
  await writeStandinProfile(
    home,
    base,
    [...(options.config ?? []), ...storage.config],
    options.providers === undefined ? {} : { providers: options.providers }
  );

  let launches = 0;
  const live = async (
    prompts: readonly (string | PaneStep)[],
    args: readonly string[],
    life: LegionPaneLife = {}
  ): Promise<void> => {
    let runEnded = Promise.withResolvers<void>();
    let endedAtTurns = -1;
    const launch = launches;
    launches += 1;
    const lifeBinary = life.binary ?? binary;
    if (lifeBinary !== nativesOf) {
      await rm(path.join(home, ".omp", "natives"), { recursive: true, force: true });
      await linkOmpNatives(lifeBinary, home);
      await switchParseCache(
        await keptParseCache(nativesOf),
        await keptParseCache(lifeBinary),
        home
      );
      nativesOf = lifeBinary;
    }
    const rpc = spawnRpc(
      lifeBinary,
      {
        extensions: [
          path.resolve(import.meta.dir, "standin-send-order-extension.ts"),
          ...(options.extensions ?? []),
          options.entries?.envoy ??
            path.resolve(import.meta.dir, "../../pi-envoy/extensions/envoy.ts"),
          options.entries?.legion ?? path.resolve(import.meta.dir, "../../pi-legion"),
          ...(options.extensionsAfter ?? []),
        ],
        home,
        workspace,
        sessions,
        bin,
        args,
        ...(options.skills === undefined ? {} : { skills: options.skills }),
        env: {
          ENVOY_URL: base,
          ENVOY_NATS_URL: options.nats,
          ...(options.dispatch ? { DISPATCH_URL: base, DISPATCH_TOKEN: dispatchToken } : {}),
          ...((options.legion ?? true)
            ? {
                LEGION_DAEMON_URL: base,
                ...(options.controller
                  ? { LEGION_CONTROLLER: "1", LEGION_ROLE: "controller" }
                  : {
                      LEGION_ROLE: role,
                      LEGION_TREE: tree,
                      LEGION_ISSUE: issue,
                      LEGION_GENERATION: "1",
                    }),
                LEGION_BOOT_TOKEN: bootToken,
                LEGION_STATE_DIR: state,
                LEGION_WORKSPACE: workspace,
              }
            : {}),
          ...options.env,
          ...life.env,
          [SEND_ORDER_LAUNCH_ENV]: String(launch),
        },
        onFrame: (frame) => {
          options.onFrame?.(frame);
          if (
            "type" in frame &&
            frame.type === "agent_end" &&
            !("isTerminal" in frame && frame.isTerminal === false)
          ) {
            endedAtTurns = turnRequests().length;
            runEnded.resolve();
          }
        },
        ...(life.protocolV2 === undefined ? {} : { decoder: life.protocolV2.decoder() }),
      },
      cleanup
    );
    const adoptState = (data: unknown) => {
      const state = rpcSessionState(data);
      if (state.sessionFile !== undefined) sessionFile = state.sessionFile;
      if (state.sessionId !== undefined) sessionID = state.sessionId;
    };
    if (life.protocolV2 !== undefined) {
      const negotiated = await rpc.command({ type: "negotiate_protocol", protocolVersion: 2 });
      const { data: negotiatedState } = negotiated;
      const version = z.object({ protocolVersion: z.literal(2) }).safeParse(negotiatedState);
      if (!version.success) {
        throw new Error(`omp did not take RPC protocol v2: ${JSON.stringify(negotiated)}`);
      }
    }
    const { data: openedState } = await rpc.command({ type: "get_state" });
    adoptState(openedState);
    if (life.beforePrompts !== undefined) {
      await Promise.race([life.beforePrompts(rpc), rpc.closed]);
    }
    for (const prompt of prompts) {
      runEnded = Promise.withResolvers<void>();
      endedAtTurns = -1;
      if (typeof prompt === "string") rpc.send({ type: "prompt", message: prompt });
      else await Promise.race([prompt(requests), rpc.closed]);
      const settle = options.settledWhen;
      if (settle !== undefined) {
        await Promise.race([
          until(
            `${settle.what}, and the host to end a run after the last turn the gateway took`,
            () => settle.done(progress) && endedAtTurns === turnRequests().length
          ),
          rpc.closed,
        ]);
        if (settle.quiet !== undefined) await span(settle.quiet.ms, settle.quiet.why);
      } else {
        await settled(
          "the run the prompt started to settle",
          Promise.race([runEnded.promise, rpc.closed])
        );
      }
    }
    if (life.whileUp !== undefined) await Promise.race([life.whileUp(rpc), rpc.closed]);
    const { data: closingState } = await rpc.command({ type: "get_state" });
    adoptState(closingState);
    if (life.killAfterCallback) {
      process.kill(rpc.pid, "SIGKILL");
      const code = await rpc.exited;
      if (code === 0) throw new Error("the killed pane unexpectedly exited successfully");
    } else {
      await rpc.end();
    }
  };
  const prompts = typeof options.prompt === "string" ? [options.prompt] : options.prompt;
  await live(prompts, options.args ?? [], {
    ...(options.beforePrompts === undefined ? {} : { beforePrompts: options.beforePrompts }),
    ...(options.whileUp === undefined ? {} : { whileUp: options.whileUp }),
  });

  const transcript = async (): Promise<unknown[]> => {
    const entries: unknown[] = [];
    for (const file of await storage.list(sessions)) {
      for (const line of (await storage.read(file)).split("\n").filter(Boolean)) {
        entries.push(JSON.parse(line));
      }
    }
    return entries;
  };
  return {
    requests,
    turns: turnRequests,
    selfChecks: selfCheckRequests,
    toolResults: () => {
      const seen = new Set<string>();
      const results: ToolResult[] = [];
      for (const turn of turnRequests()) {
        for (const result of toolResultsIn(turn)) {
          if (seen.has(result.tool_use_id)) continue;
          seen.add(result.tool_use_id);
          results.push(result);
        }
      }
      return results;
    },
    transcript,
    transcriptEntries: async (customType) =>
      customEntriesIn(await transcript(), customType).map(({ data }) => data),
    transcriptRecords: async (customType) => transcriptRecordsIn(await transcript(), customType),
    resume: async (more, prompt, life) => {
      scripted.push(...more);
      await live(
        typeof prompt === "string" ? [prompt] : prompt,
        ["--resume", (await session()).id],
        life
      );
    },
    workspace,
    root,
    home,
    sessions,
    storage,
    session,
  };
}
