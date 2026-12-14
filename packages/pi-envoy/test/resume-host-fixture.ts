import { expect } from "bun:test";
import { createHash } from "node:crypto";
import { closeSync, createReadStream, fstatSync, openSync, readSync } from "node:fs";
import { chmod, cp, mkdir, readdir, readFile, rm, stat, writeFile } from "node:fs/promises";
import * as path from "node:path";
import type { SessionAnswer } from "@legion/contracts";
import { githubDefaultBranchWorkflowSubject, roleTopic } from "@legion/contracts";
import { SHELL_OUTPUT_MAX } from "@legion/contracts/agent-stream";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer";
import {
  type Block,
  type Cleanup,
  call,
  isSelfCheck,
  isSummarization,
  type LegionPane,
  messageStream,
  type PaneTranscriptStorage,
  type Request,
  type Rpc,
  type RpcFrameDecoder,
  roleLaneEnvelope,
  rpcSessionState,
  runLegionPane,
  sendRelayFrame,
} from "@legion/pi-shared/test/omp-harness";
import { endsWhole, writtenLines } from "@legion/test-fixtures/transcript-lines";
import { settled, until } from "@legion/test-fixtures/wait";
import { connect, createInbox, headers, type Msg, type NatsConnection, StringCodec } from "nats";
import { z } from "zod";
import charter from "../extensions/askgate/askgate-system.md" with { type: "text" };
import rules from "../extensions/askgate/rule-check-system.md" with { type: "text" };
import checks from "./resume-host-checks.json";
import { type ContextDigest, contextDigest } from "./resume-host-context-digest";
import {
  type HostHistoryCounts,
  RESUME_HOST_PREFIX_GATE,
  RESUME_HOST_TRACE,
  RESUME_PROOF_ROOT,
  type ResumeHostEvent,
  withHostHistoryCounts,
} from "./resume-host-contract";
import { assertEffectsAfterAdmission, assertStoredCoverage } from "./resume-host-coverage";
import { ITEM, LIST } from "./session-answers-requests";

export const HOUR = 3_600_000;
export const START = Date.parse("2026-12-01T00:00:00.000Z");
export const RECORD_CAP = checks.recordAccounting.maxEncodedUtf8BytesExclusive;
export const COLD_GUARD_MS = 300_000;
export const TWO_LIFE_GUARD_MS = 360_000;
const DRIVER = path.join(import.meta.dir, "resume-host-driver.ts");
const CLI_ENTRY = path.resolve(import.meta.dir, "../../envoy-client/bin/dispatch.ts");
const ENVOY_ENTRY = path.resolve(import.meta.dir, "../extensions/envoy.ts");
const LEGION_ENTRY = path.resolve(import.meta.dir, "../../pi-legion/extensions/legion.ts");
const CODEC = StringCodec();
// The frozen prefix gate POSTs only to a loopback HTTP endpoint it names by host
// (`127.0.0.1`, `localhost` or `[::1]`, `holdPrefix` in test/session/resume-host-trace.ts), so the
// gate cannot sit on the stand-in's random 127/8 address and listens on this one alone.
const GATE_HOST = "127.0.0.1";
export const GATE_PATH = "/proof/hold-history";

// Keep complete words and full rendered answer messages. This is deliberately not a short
// stand-in for the former fixture's 2,000-character answer or 3,000-character reviewed write.
export const ANSWER_WORDS = [
  LIST,
  "Keep the release on the tested revision. The session that resumes must recover the same current role, the same command receipts and the same answers that a complete transcript supplies. A transport acknowledgement is not an authorization to execute a command, and a newer record from an abandoned branch must not replace the role of the active branch.",
  "For the storage check, use only the disposable database made for this run. Read a transcript through the storage that owns it rather than through the filesystem. Keep the session header, the original request anchors and the exact words of every answer. Report the actual bytes returned by the backend, including the encoded reducer states and the entry identifier set.",
  "Do not rerun a person's shell command when its previous delivery already launched it. Restore the handled attempt before asking Dispatch to accept a fresh copy. If that answer needs entries before the compaction cut, wait for the actual read to finish before accepting, replying, showing a card or starting a model request. A receipt belonging to another addressed session grants no permission here.",
  "The first model request must contain the original answer blocks in their original positions, followed by the replacement sentence that says which list is current. Preserve the delivery timestamp beside each card and the listener clock information. A replay notice that was handed to the session stays handed after a restart; a held notice retains the text and position of its first occurrence.",
  "Keep all compactions in the accounting. A missing resume record is a failure, not an opportunity to skip the sample. Measure five and ten days with two, six and twelve cards each hour, four actual user turns per hour and one compaction every four hours. Inspect early, middle and final cuts with the actual compiled host and both active plugins. Compare them with an independent complete-history launch of the same fixture.",
  "Keep the phase reminder's count and report suppression, while asking the daemon afresh whether any work is owed. A recreated workspace notice belongs to this process, not an older process or an abandoned branch. Preserve all of these words in the canonical answer body; reducing the body to a repeated character would not exercise the production encoding or the real consumer.",
].join("\n\n");
export const CARD_WORDS = ANSWER_WORDS.slice(0, 1_024);
export const GATE_QUESTION = `Should the release keep the following verification requirements?\n\n${ANSWER_WORDS}\n\n${ANSWER_WORDS}`;

export function required(name: string) {
  const value = process.env[name];
  if (!value) throw new Error(`${name} is required for the real compiled-host proof`);
  return value;
}
export function digest(value: string | Uint8Array) {
  return createHash("sha256").update(value).digest("hex");
}
export async function fileDigest(file: string) {
  const hash = createHash("sha256");
  for await (const chunk of createReadStream(file)) hash.update(chunk);
  return hash.digest("hex");
}
export function records(text: string): Record<string, unknown>[] {
  if (!text.endsWith("\n")) throw new Error("a stopped host left an incomplete transcript line");
  return text
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line));
}
/**
 * The transcript with no resume record on any compaction, for an arm whose host must fold the
 * whole history from init: a record left on an older compaction would let it compose from that
 * record. Records name stored entries by their physical byte ranges, so each stripped compaction
 * line keeps its UTF-8 width, padded with JSON whitespace before its own line ending, and every
 * other line, the fixed-width title slot among them, keeps its bytes.
 */
export function withoutResume(text: string) {
  return text
    .split("\n")
    .map((line, index) => {
      const ending = line.endsWith("\r") ? "\r" : "";
      const body = line.slice(0, line.length - ending.length);
      if (!body) return line;
      const entry = JSON.parse(body);
      if (entry.type !== "compaction" || !("resume" in entry)) return line;
      delete entry.resume;
      const stripped = JSON.stringify(entry);
      const width = Buffer.byteLength(body, "utf8");
      const needed = Buffer.byteLength(stripped, "utf8");
      if (needed > width) {
        throw new Error(
          `compaction ${entry.id} on line ${index + 1} needs ${needed} UTF-8 bytes without its resume record, more than its ${width}-byte line`
        );
      }
      return `${stripped}${" ".repeat(width - needed)}${ending}`;
    })
    .join("\n");
}
export function jsonLines<T>(file: string): Promise<T[]> {
  return jsonLinesFrom<T>(file, 0);
}
/** The JSON lines a stopped writer appended to `file` from byte `offset` on. */
export async function jsonLinesFrom<T>(file: string, offset: number, end?: number): Promise<T[]> {
  const text = await Bun.file(file).slice(offset, end).text();
  if (!endsWhole(text)) throw new Error(`unfinished observation line in ${file}`);
  return writtenLines(text, "gone").map((line) => JSON.parse(line));
}
/** How many complete lines `file` holds now, read only past the bytes counted before: a cell's
 * host trace grows to many megabytes, and every stand-in answer stamps its position with this. */
function lineCounter(file: string): () => number {
  let counted = 0;
  let lines = 0;
  return () => {
    const descriptor = openSync(file, "r");
    try {
      const size = fstatSync(descriptor).size;
      if (size < counted) throw new Error(`${file} shrank while the proof was counting its lines`);
      if (size > counted) {
        const chunk = Buffer.alloc(size - counted);
        let received = 0;
        while (received < chunk.length) {
          const count = readSync(
            descriptor,
            chunk,
            received,
            chunk.length - received,
            counted + received
          );
          if (count === 0) throw new Error(`${file} ended before its observed byte size`);
          received += count;
        }
        // Only whole lines count: a line still being appended is the next one's position.
        const last = chunk.lastIndexOf(10);
        for (let at = chunk.indexOf(10); at !== -1 && at <= last; at = chunk.indexOf(10, at + 1))
          lines++;
        counted += last + 1;
      }
      return lines;
    } finally {
      closeSync(descriptor);
    }
  };
}

export interface ObserverRow {
  phase: string;
  sessionId: string;
  loaded: boolean;
  loads: HostHistoryCounts;
  fences: number;
  fenceOperations: Record<string, number>;
  fallbacks: Record<string, number>;
  recordDigest?: string;
}
interface Effect {
  path: string;
  body: Record<string, unknown>;
  tracePosition: number;
}
interface Sent {
  id: string;
  body: string;
  envelope: string;
  sessionId: string;
}
export interface ProofServices {
  now: number;
  items: SessionAnswer[];
  stream: string;
  gap: boolean;
  owed: boolean;
  failGateRecord: boolean;
  askWaiting: boolean;
  mode: "normal" | "active" | "gate" | "gate-subscribe" | "subscribe" | "claim-side";
  replies: (readonly Block[])[];
  /** Real scripted provider response ids are unique within the fixture and repeat across paired arms. */
  responseLife: number;
  responseSequence: number;
  workflowRefusals: number;
  topics: string[];
  effects: Effect[];
  wire: Effect[];
  sends: Map<string, Sent>;
  /** Each body the host's real prefix gate POSTed, in order. */
  gateRequests: Record<string, unknown>[];
  holdProvider?: PromiseWithResolvers<void>;
  holdSummary?: PromiseWithResolvers<void>;
  summaryHeld?: PromiseWithResolvers<void>;
  nextInputTokens: number;
  nextStopReason?: "max_tokens";
  gate: PromiseWithResolvers<void>;
  held: PromiseWithResolvers<void>;
}
export interface Proof {
  pane: LegionPane;
  services: ProofServices;
  connection: NatsConnection;
  /** The build every life runs unless a life names another (`life`'s `binary`). */
  binary: string;
  /** The actual plugin entries both lives load, as the host resolves their paths. */
  entries: { envoy: string; legion: string };
  trace: string;
  traceLines: () => number;
  observations: string;
  driverOutput: string;
  output: string;
  observer: string;
  /** The real prefix gate's endpoint: `OMP_TEST_RESUME_PREFIX_GATE_URL` for a held life. */
  gateUrl: string;
  frames: object[];
  activeLegion: boolean;
  controller: boolean;
  relayAdmissions: number;
  requestStart: number;
  sequence: number;
  life: number;
  now: number;
  cleanup: Cleanup;
}

/** The custom message this RPC frame ended, when it has the requested type. */
export function customMessage(frame: object, customType: string): object | undefined {
  if (!("type" in frame) || frame.type !== "message_end" || !("message" in frame)) return undefined;
  const message = frame.message;
  return typeof message === "object" &&
    message !== null &&
    "customType" in message &&
    message.customType === customType
    ? message
    : undefined;
}

/** The host reports failed extension callbacks as frames instead of rejecting the RPC command.
 * A real plugin or observer failure cannot count as a successful partial startup. */
function assertFixtureQuiet(proof: Pick<Proof, "frames" | "observer">) {
  const errors = proof.frames.filter(
    (frame) => "type" in frame && frame.type === "extension_error"
  );
  expect(errors, "an actual plugin or fixture callback failed inside the host").toEqual([]);
}
/** Run a fixture command and wait for its handler, not only its routing (`Rpc.prompt`). */
async function fixtureCommand(
  proof: Pick<Proof, "frames" | "observer">,
  rpc: Rpc,
  message: string
) {
  const result = await rpc.prompt(message);
  expect(result.type, `${message} must settle through its own prompt_result`).toBe("prompt_result");
  expect(result.status, `${message} must complete`).toBe("completed");
  assertFixtureQuiet(proof);
}
function command(proof: Proof, rpc: Rpc, input: object) {
  return fixtureCommand(proof, rpc, `/resume-proof ${JSON.stringify(input)}`);
}
export async function clock(proof: Proof, rpc: Rpc, at: number) {
  proof.now = at;
  proof.services.now = at;
  await command(proof, rpc, { action: "clock", at });
}
export function flush(proof: Proof, rpc: Rpc) {
  return command(proof, rpc, { action: "flush" });
}
/** Append a soft compaction through the actual manager that keeps from `keep`, an entry it holds. */
export function cut(proof: Proof, rpc: Rpc, keep: string) {
  return command(proof, rpc, { action: "cut", keep });
}
export function status(proof: Pick<Proof, "frames" | "observer">, rpc: Rpc) {
  return fixtureCommand(proof, rpc, "/resume-reader-status");
}
/** The shape of a context digest a driver row or an evidence file carries (`ContextDigest`). */
export const ContextDigestSchema = z.object({
  messages: z.number().int().nonnegative(),
  bytes: z.number().int().positive(),
  sha256: z.string().regex(/^[0-9a-f]{64}$/),
});
/**
 * The digest of the live session's whole message array, taken inside the actual host by the
 * driver's `context-digest` action from the host's own registry: the row that action wrote after
 * this call began, never an earlier one.
 */
export async function liveContextDigest(proof: Proof, rpc: Rpc): Promise<ContextDigest> {
  const from = (await stat(proof.driverOutput)).size;
  await command(proof, rpc, { action: "context-digest" });
  const rows = await jsonLinesFrom<{ phase: string; context?: unknown }>(proof.driverOutput, from);
  return ContextDigestSchema.parse(rows.findLast((row) => row.phase === "context-digest")?.context);
}

/** One logical frame the host sent in protocol v2 chunks: how many chunk lines carried it, and the
 *  frame's UTF-8 byte length that each chunk declared and the host's own decoder held it to. */
export interface ChunkedFrame {
  readonly chunks: number;
  readonly byteLength: number;
}
/** What every measured run records of the protocol v2 transport it read through. */
export interface RpcV2Evidence {
  readonly harness: string;
  readonly harnessSha256: string;
  readonly decoderSourceSha256: string;
  readonly decoderModuleSha256: string;
  /** The decoder module's own reassembly limit. */
  readonly maxReassembledBytes: number;
}
/** The frozen host's protocol v2 reassembly, which the context-equivalence lane alone reads. */
export interface RpcV2Transport {
  /** A fresh decoder of the host's own for one child, noting each chunked frame it completes. */
  decoder(): RpcFrameDecoder;
  /** The logical frames the decoders completed from chunks, each with its chunks. */
  readonly chunked: WeakMap<object, ChunkedFrame>;
  readonly evidence: RpcV2Evidence;
}
/** The host's own limits (`rpc-frame.ts`): a decoder module that raised either is not its own. */
const MAX_RPC_FRAME_BYTES = 1024 * 1024;
const MAX_RPC_REASSEMBLED_BYTES = 64 * 1024 * 1024;
let rpcV2: Promise<RpcV2Transport> | undefined;
function isFrameDecoder(value: unknown): value is RpcFrameDecoder {
  return (
    typeof value === "object" && value !== null && typeof Reflect.get(value, "push") === "function"
  );
}
/**
 * The context-equivalence lane's protocol v2 transport, loaded once per process. Its decoder is
 * the integrated host's own `RpcFrameDecoder`, from the module the proof packet built of
 * `rpc-frame.ts` (`LEGION_TEST_OMP_RPC_DECODER`). That module's bytes, and the integrated source's
 * `rpc-frame.ts`, must hash as the packet bound them, and the module must export the decoder with
 * the host's 1 MiB frame and 64 MiB reassembly limits unchanged.
 */
export function rpcV2Transport(): Promise<RpcV2Transport> {
  rpcV2 ??= loadRpcV2Transport();
  return rpcV2;
}
async function loadRpcV2Transport(): Promise<RpcV2Transport> {
  const decoderModule = required("LEGION_TEST_OMP_RPC_DECODER");
  const decoderModuleSha256 = await fileDigest(decoderModule);
  expect(decoderModuleSha256, "the RPC v2 decoder must be the packet's built module").toBe(
    required("LEGION_TEST_OMP_RPC_DECODER_SHA256")
  );
  const source = required("LEGION_TEST_OMP_SOURCE");
  const decoderSourceSha256 = await fileDigest(
    path.join(source, "packages/coding-agent/src/modes/rpc/rpc-frame.ts")
  );
  expect(
    decoderSourceSha256,
    "the decoder module must be built from the integrated host's own rpc-frame.ts"
  ).toBe(required("LEGION_TEST_OMP_RPC_DECODER_SOURCE_SHA256"));
  // The packet names the module at run time; the plugin workspace installs no host SDK to import.
  const loaded: unknown = await import(decoderModule);
  if (typeof loaded !== "object" || loaded === null) {
    throw new Error("the RPC v2 decoder module exports nothing");
  }
  const Decoder: unknown = Reflect.get(loaded, "RpcFrameDecoder");
  if (typeof Decoder !== "function") throw new Error("the module exports no RpcFrameDecoder");
  expect(Reflect.get(loaded, "MAX_RPC_FRAME_BYTES")).toBe(MAX_RPC_FRAME_BYTES);
  expect(Reflect.get(loaded, "MAX_RPC_REASSEMBLED_BYTES")).toBe(MAX_RPC_REASSEMBLED_BYTES);
  const harness = path.resolve(import.meta.dir, "../../pi-shared/test/omp-harness.ts");
  const chunked = new WeakMap<object, ChunkedFrame>();
  return {
    decoder() {
      const decoder: unknown = Reflect.construct(Decoder, []);
      if (!isFrameDecoder(decoder)) throw new Error("the host's RpcFrameDecoder has no push()");
      let chunks = 0;
      return {
        push(value) {
          // The host's decoder checks every chunk; this only notes the ones it took.
          const frame = decoder.push(value);
          if (typeof value !== "object" || value === null) return frame;
          if (Reflect.get(value, "type") !== "rpc_chunk") return frame;
          chunks++;
          if (frame !== undefined) {
            chunked.set(frame, { chunks, byteLength: Number(Reflect.get(value, "byteLength")) });
            chunks = 0;
          }
          return frame;
        },
      };
    },
    chunked,
    evidence: {
      harness,
      harnessSha256: await fileDigest(harness),
      decoderSourceSha256,
      decoderModuleSha256,
      maxReassembledBytes: MAX_RPC_REASSEMBLED_BYTES,
    },
  };
}

/** What every context-equivalence arm records of the `get_messages` it asked for on protocol v2. */
interface RpcContextRead extends RpcV2Evidence {
  /** The version the host answered this life's `negotiate_protocol` with. */
  readonly protocolVersion: number;
}
/** A `get_messages` reply the host sent whole. */
interface RpcContextAnswer extends RpcContextRead {
  /** The digest of the reply's message array. */
  readonly digest: ContextDigest;
  /** The chunks that carried a reply larger than one physical frame. */
  readonly chunked?: ChunkedFrame;
  /** The reply's UTF-8 byte size: its chunks' declared length, or that of the one frame it was. */
  readonly replyBytes: number;
  readonly refusal?: undefined;
}
/** A `get_messages` reply the host refused past its reassembly limit. */
interface RpcContextRefusal extends RpcContextRead {
  /** The host's refusal, with the id of the command it refused. */
  readonly refusal: { readonly id: string; readonly error: string };
  readonly digest?: undefined;
  readonly chunked?: undefined;
  readonly replyBytes?: undefined;
}
/** What one context-equivalence arm read: the reply's digest or the host's refusal, never both. */
export type RpcContextReply = RpcContextAnswer | RpcContextRefusal;
const RpcResponseSchema = z.object({
  type: z.literal("response"),
  id: z.string().optional(),
  command: z.string(),
  success: z.boolean(),
  error: z.string().optional(),
  data: z.unknown(),
});
/** This life's first RPC response to `command`, among its frames from `from` on. */
function responseTo(proof: Proof, command: string, from = 0) {
  for (const frame of proof.frames.slice(from)) {
    const response = RpcResponseSchema.safeParse(frame);
    if (response.success && response.data.command === command) return response.data;
  }
  return undefined;
}
/**
 * The actual `get_messages` reply of a context-equivalence life, asked for once and whole and read
 * through the host's own v2 decoder: its message array's digest, by the steps the driver takes of
 * the live array, the chunks that carried it and its UTF-8 byte size. With `mayRefuse`, the host's
 * refusal of a reply past its reassembly limit is the answer instead; every other failure fails
 * the caller.
 */
export async function rpcContextDigest(
  proof: Proof,
  rpc: Rpc,
  transport: RpcV2Transport,
  mayRefuse: boolean
): Promise<RpcContextReply> {
  const negotiated = z
    .object({ protocolVersion: z.number() })
    .parse(responseTo(proof, "negotiate_protocol")?.data);
  const read = { ...transport.evidence, protocolVersion: negotiated.protocolVersion };
  const from = proof.frames.length;
  let reply: Record<string, unknown>;
  try {
    reply = await rpc.command({ type: "get_messages" });
  } catch (error) {
    const refused = responseTo(proof, "get_messages", from);
    if (
      !mayRefuse ||
      refused?.success !== false ||
      refused.error !== "RPC response exceeded the transport limit" ||
      refused.id === undefined
    ) {
      throw error;
    }
    return { ...read, refusal: { id: refused.id, error: refused.error } };
  }
  const { messages } = z.object({ messages: z.array(z.unknown()) }).parse(reply.data);
  const chunked = transport.chunked.get(reply);
  return {
    ...read,
    digest: contextDigest(messages),
    ...(chunked === undefined ? {} : { chunked }),
    // A reply that came unchunked fit one 1 MiB physical frame, so writing it again is small.
    replyBytes: chunked?.byteLength ?? Buffer.byteLength(JSON.stringify(reply)),
  };
}
const SettledState = z.object({
  isSettled: z.boolean(),
  queuedMessageCount: z.number().int().nonnegative(),
});

export async function idle(rpc: Rpc) {
  await settled(
    "the actual host to become idle with no pending messages",
    until("the host's settled state", async () => {
      const reply = await rpc.command({ type: "get_state" });
      const data = SettledState.parse(reply.data);
      return data.isSettled && data.queuedMessageCount === 0 ? true : undefined;
    })
  );
}
export async function prompt(
  proof: Proof,
  rpc: Rpc,
  text: string,
  mode: ProofServices["mode"] = "normal"
) {
  proof.services.mode = mode;
  await rpc.prompt(text);
  await idle(rpc);
}
function direct(sid: string, id: string, body: string, event: string, at: number) {
  const actor = { id: "person", kind: "user" };
  return JSON.stringify({
    dedupe_key: `send-${event}`,
    event_id: event,
    issued_at: at,
    payload: JSON.stringify({
      event: {
        actor,
        issue_key: null,
        type: "message.created",
        payload: {
          author: actor,
          body,
          created_at: new Date(at).toISOString(),
          deliveries: [],
          id,
          in_reply_to: null,
          issue_key: null,
          target: `session:${sid}`,
        },
      },
      delivery: { attempt: 1, mode: "steer" },
    }),
    payload_summary: body,
    source: "dispatch",
    source_event_id: event,
    topic: `notifications.agent.${sid}`,
    trace_id: event,
  });
}
export function sessionId(proof: Proof) {
  const request = proof.pane.requests.findLast((item) => item.path === "/v1/interests/subscribe");
  const id = request?.body.session_id;
  if (typeof id !== "string" || !id)
    throw new Error("the actual plugin did not register its NATS consumer");
  return id;
}
export async function relay(proof: Proof, envelope: string, gap = false) {
  const sid = sessionId(proof);
  const frameHeaders = headers();
  if (gap) frameHeaders.set(RelayHeader.gap, "true");
  // The shared sender supplies the protocol headers. This NATS request waits past
  // received/progress for the consumer's durable done, instead of mistaking admission for write.
  await sendRelayFrame({
    connection: {
      async request(subject, payload) {
        const inbox = createInbox();
        const replies = proof.connection.subscribe(inbox);
        frameHeaders.set(RelayHeader.streamID, proof.services.stream);
        proof.connection.publish(subject, payload, { reply: inbox, headers: frameHeaders });
        let first: Msg | undefined;
        try {
          for await (const reply of replies) {
            const word = CODEC.decode(reply.data);
            // The server's empty no-responders status, before the session subscribed its deliver
            // subject: no answer at all, so the shared sender sends the frame again.
            if (word === "" && first === undefined)
              throw new Error("the session's deliver subject has no responder yet");
            if (word === "received") {
              proof.relayAdmissions++;
              first ??= reply;
              continue;
            }
            if (word === "progress" && first !== undefined) continue;
            // The session's own first word is the frame's answer (`relayFirstAnswers`): a frame it
            // took answers `received` and is returned once its durable `done` came; a first word
            // that took no frame is returned as it is, so the shared sender names what it means.
            if (first === undefined) return reply;
            if (word === "done") return first;
            if (word === "nak")
              throw new Error("the real consumer refused a frame it had received");
            throw new Error(
              `the real consumer answered an unknown relay word ${JSON.stringify(word)}`
            );
          }
          throw new Error("the real NATS reply stream closed before durable completion");
        } finally {
          replies.unsubscribe();
        }
      },
    },
    newHeaders: () => frameHeaders,
    sessionID: sid,
    subject: `notifications.agent.${sid}`,
    payload: CODEC.encode(envelope),
    seq: ++proof.sequence,
    storedAt: new Date(proof.now).toISOString(),
  });
}
export async function send(proof: Proof, rpc: Rpc, label: string, body: string) {
  const from = proof.pane.requests.length;
  const hash = digest(label);
  const id = `${hash.slice(0, 8)}-${hash.slice(8, 12)}-4${hash.slice(13, 16)}-8${hash.slice(17, 20)}-${hash.slice(20, 32)}`;
  const sid = sessionId(proof);
  const envelope = direct(sid, id, body, `send-${label}`, proof.now);
  proof.services.sends.set(id, { id, body, envelope, sessionId: sid });
  await relay(proof, envelope);
  if (!body.startsWith("!") && !body.startsWith("/")) await providerSaw(proof, from, body);
  await idle(rpc);
  return { id, body, envelope };
}
export async function card(proof: Proof, rpc: Rpc, label: string) {
  const from = proof.pane.requests.length;
  // Use the actual listener's role-envelope helper; only its event time is the fixture clock.
  const raw = JSON.parse(
    roleLaneEnvelope(
      roleTopic("legion-resume-proof-2-implementer"),
      `${label}\n${CARD_WORDS}`,
      label
    )
  );
  raw.issued_at = proof.now;
  await relay(proof, JSON.stringify(raw));
  await providerSaw(proof, from, label);
  await idle(rpc);
  return JSON.stringify(raw);
}

export async function pictureCard(proof: Proof, rpc: Rpc, label: string) {
  const from = proof.pane.requests.length;
  const sid = sessionId(proof);
  const actor = { id: "person", kind: "user" };
  const body = `${label}\n\n![shot.png](dispatch://PROOF-2/artifact/resume-picture@v1)`;
  await relay(
    proof,
    JSON.stringify({
      dedupe_key: `picture-${label}`,
      event_id: `dispatch-picture-${label}`,
      issued_at: proof.now,
      source: "dispatch",
      source_event_id: label,
      topic: `notifications.agent.${sid}`,
      payload: JSON.stringify({
        actor,
        issue_key: "PROOF-2",
        notify: true,
        type: "comment.created",
        payload: {
          author: actor,
          body,
          created_at: new Date(proof.now).toISOString(),
          id: "77777777-7777-4777-8777-777777777777",
          issue_key: "PROOF-2",
          project_key: "PROOF",
        },
      }),
    })
  );
  await providerSaw(proof, from, label);
  await idle(rpc);
}
function stream(blocks: readonly Block[], id: string, inputTokens = 5, stopReason?: "max_tokens") {
  const original = messageStream(blocks, id, inputTokens);
  const body =
    stopReason === undefined
      ? original
      : original.replace('"stop_reason":"end_turn"', '"stop_reason":"max_tokens"');
  return new Response(body, { headers: { "content-type": "text/event-stream" } });
}
function quote(word: string) {
  return `'${word.replaceAll("'", "'\\''")}'`;
}
const CHARTER_OPENING = JSON.stringify(charter.trimStart().split("\n")[0]).slice(1, -1);
const RULES_OPENING = JSON.stringify(rules.trimStart().split("\n")[0]).slice(1, -1);

export async function startProof(options: {
  output: string;
  cleanup: Cleanup;
  storage?: PaneTranscriptStorage;
  entries?: { envoy: string; legion: string };
  binary?: { readonly file: string; readonly sha256: string };
  extensionsBefore?: readonly string[];
  legion?: boolean;
  controller?: boolean;
  workflowRefusals?: number;
  images?: boolean;
  config?: readonly string[];
  env?: Record<string, string>;
  /** False leaves `OMP_TEST_RESUME_HOST_TRACE` unset in every life: the transparency lanes. */
  trace?: boolean;
}): Promise<Proof> {
  const binary = options.binary?.file ?? required("LEGION_TEST_OMP");
  const nats = required("LEGION_TEST_NATS_URL");
  const source = required("LEGION_TEST_OMP_SOURCE");
  const binarySha256 = await fileDigest(binary);
  expect(binarySha256, "the compiled host must match the external build manifest").toBe(
    options.binary?.sha256 ?? required("LEGION_TEST_OMP_SHA256")
  );
  const output = path.resolve(options.output);
  if (!output.startsWith(`${RESUME_PROOF_ROOT}/`))
    throw new Error("proof output must be under /legion/scratch/tmp");
  await mkdir(output, { recursive: true });
  const entries = options.entries ?? { envoy: ENVOY_ENTRY, legion: LEGION_ENTRY };
  const imageFile = path.resolve(
    import.meta.dir,
    "../../dispatch/e2e/__screenshots__/visual/project-document-dark.png"
  );
  const image = options.images ? await readFile(imageFile) : undefined;
  const observer = path.join(source, "packages/coding-agent/test/session/resume-tail-observer.ts");
  const trace = path.join(output, "host.jsonl");
  const observations = path.join(output, "observer.jsonl");
  const driverOutput = path.join(output, "driver.jsonl");
  for (const file of [trace, observations, driverOutput]) await writeFile(file, "");
  const traceLines = lineCounter(trace);
  const services: ProofServices = {
    now: START,
    items: [],
    stream: "standin-stream",
    gap: false,
    owed: false,
    failGateRecord: false,
    askWaiting: false,
    mode: "normal",
    topics: [],
    effects: [],
    wire: [],
    replies: [],
    workflowRefusals: options.workflowRefusals ?? 0,
    nextInputTokens: 5,
    responseLife: 0,
    responseSequence: 0,
    sends: new Map(),
    gateRequests: [],
    gate: Promise.withResolvers<void>(),
    held: Promise.withResolvers<void>(),
  };
  // The host's real prefix gate: one POST per held load, answered only once the test has seen
  // every external effect while the load was held and releases `services.gate`.
  const gateServer = Bun.serve({
    hostname: GATE_HOST,
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      if (request.method !== "POST" || url.pathname !== GATE_PATH) {
        return Response.json(
          { error: `no gate route ${request.method} ${url.pathname}` },
          { status: 404 }
        );
      }
      const body: unknown = await request.json();
      if (typeof body !== "object" || body === null || Array.isArray(body)) {
        return Response.json({ error: "the prefix gate takes a JSON object" }, { status: 400 });
      }
      const fields = body as Record<string, unknown>;
      services.gateRequests.push(fields);
      services.wire.push({ path: GATE_PATH, body: fields, tracePosition: traceLines() });
      services.held.resolve();
      await services.gate.promise;
      return new Response(null, { status: 204 });
    },
  });
  options.cleanup.push(async () => {
    services.gate.resolve();
    await gateServer.stop(true);
  });
  const gateUrl = `http://${GATE_HOST}:${gateServer.port}${GATE_PATH}`;
  let dispatch = "";
  let root = "";
  const frames: object[] = [];
  const controllerRegistration = options.controller
    ? JSON.parse(
        await readFile(
          path.resolve(
            import.meta.dir,
            "../../contracts/fixtures/daemon-api/register-controller.json"
          ),
          "utf8"
        )
      )
    : undefined;
  // The daemon's golden health answer, read by the controller's boot check (`GET /healthz`) for
  // the project it serves before it registers.
  const controllerHealth = options.controller
    ? JSON.parse(
        await readFile(
          path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/health.json"),
          "utf8"
        )
      )
    : undefined;
  const env: Record<string, string> = {
    OMP_TEST_PROOF_NOW: String(START),
    OMP_TEST_PROOF_DRIVER_OUTPUT: driverOutput,
    OMP_TEST_RESUME_OBSERVATIONS: observations,
    OMP_TEST_RESUME_PREPARE_RECORD: "0",
    ...(options.trace === false ? {} : { [RESUME_HOST_TRACE]: trace }),
    LEGION_STALL_RESUME_MS: "600000",
    LEGION_STALL_WAITING_MS: "600000",
    LEGION_STALL_REMINDER_MS: "600000",
    LEGION_CLAIM_FIRST_TURN_BOUND_MS: "100",
    OMP_ASKGATE: "warn",
    LEGION_PROJECT: "resume",
    OMP_ASKGATE_RECORD_PROJECT: "PROOF",
    // The daemon always names the project's Slack channels to the controller it launches, empty
    // for none (`daemonControllerSlackChannels`).
    ...(options.controller ? { LEGION_PROJECT: "legion", LEGION_SLACK_CHANNELS: "" } : {}),
    ...options.env,
  };
  const initialObservation = { frames, observer };
  const scriptedBlocks = (mode: ProofServices["mode"]): readonly Block[] => {
    switch (mode) {
      case "gate":
      case "gate-subscribe":
        return [
          call("bash", {
            // A quoted here-document in a double-quoted substitution: bash expands nothing in its
            // body and strips the newline before the delimiter, so the CLI gets GATE_QUESTION's
            // exact bytes, and AskGate reads the value as literal (`heredocSubstitution`). A
            // single-quoted word writes each apostrophe as `'\''`, whose backslash AskGate does not
            // read, and `--question-file -` would post the body's final newline.
            command: `${dispatch} ask --issue PROOF-2 --question "$(cat <<'EOF'\n${GATE_QUESTION}\nEOF\n)"`,
          }),
          ...(mode === "gate-subscribe"
            ? [call("envoy_subscribe", { topics: services.topics })]
            : []),
        ];
      case "subscribe":
        return [call("envoy_subscribe", { topics: services.topics })];
      case "claim-side":
        return [call("envoy_role_set", { role: "proof-abandoned" })];
      default:
        return [
          {
            type: "text",
            // Repeated filler trips the host's loop guard and skips normal stop-time producers.
            text: services.askWaiting
              ? "I am waiting on a person to decide."
              : `${mode === "active" ? "The phase still needs work." : "WAITING: verification has been recorded."} The requested words remain intact.`,
          },
        ];
    }
  };
  const pane = await runLegionPane(
    binary,
    [],
    {
      name: "resume",
      nats,
      role: "implementer",
      tree: "PROOF-1",
      issue: "PROOF-2",
      prompt: "Begin the isolated real-plugin resume fixture.",
      legion: options.legion,
      dispatch: true,
      storage: options.storage,
      entries,
      extensions: [...(options.extensionsBefore ?? []), DRIVER],
      extensionsAfter: [observer],
      env,
      controller: options.controller,
      onFrame: (frame) => frames.push(frame),
      responseHeaders: () => ({ Date: new Date(services.now).toUTCString() }),
      providers: options.images
        ? [{ provider: "standin", models: ["standin-model"], images: true }]
        : undefined,
      config: options.config ?? [
        "compaction:",
        "  keepRecentTokens: 1",
        "  methodOrder: [soft]",
        "  enabled: false",
        "retry:",
        "  enabled: false",
      ],
      prepare: async (paths) => {
        root = paths.root;
        dispatch = path.join(paths.bin, "dispatch");
        await writeFile(
          dispatch,
          `#!/bin/sh\nexport BUN_RUNTIME_TRANSPILER_CACHE_PATH=0\nexec ${quote(process.execPath)} ${quote(CLI_ENTRY)} "$@"\n`
        );
        await chmod(dispatch, 0o755);
        const config = path.join(paths.root, "envoy.json");
        await writeFile(config, "{}\n");
        env.ENVOY_CONFIG_FILE = config;
      },
      answer: (url, body) => {
        const route = url.pathname;
        services.wire.push({ path: route, body, tracePosition: traceLines() });
        if (route === "/anthropic/v1/messages") {
          const request = { path: route, body };
          const responseId = `proof-${services.responseLife}-${++services.responseSequence}`;
          if (isSummarization(request)) {
            services.summaryHeld?.resolve();
            const response = () =>
              stream(
                [
                  {
                    type: "text",
                    text: "The tested work, accepted messages, decisions and current task remain unchanged.",
                  },
                ],
                responseId
              );
            return services.holdSummary ? services.holdSummary.promise.then(response) : response();
          }
          const system = JSON.stringify(body.system ?? null);
          if (system.includes(CHARTER_OPENING))
            return stream([{ type: "text", text: '{"decision":"allow"}' }], responseId);
          if (system.includes(RULES_OPENING))
            return stream([{ type: "text", text: '{"matches":[],"reason":""}' }], responseId);
          if (isSelfCheck(request))
            return stream(
              [{ type: "text", text: services.askWaiting ? "WAITING" : "PROCEEDING" }],
              responseId
            );
          services.effects.push({ path: route, body, tracePosition: traceLines() });
          const mode = services.mode;
          services.mode = "normal";
          const blocks = services.replies.shift() ?? scriptedBlocks(mode);
          const inputTokens = services.nextInputTokens;
          services.nextInputTokens = 5;
          const stopReason = services.nextStopReason;
          services.nextStopReason = undefined;
          return services.holdProvider === undefined
            ? stream(blocks, responseId, inputTokens, stopReason)
            : services.holdProvider.promise.then(() =>
                stream(blocks, responseId, inputTokens, stopReason)
              );
        }
        if (image && route === "/api/v1/issues/PROOF-2/artifacts/resume-picture") {
          return Response.json({
            id: "resume-picture-id",
            name: "shot.png",
            kind: "image",
            versions: [{ number: 1, mime: "image/png", size: image.byteLength }],
          });
        }
        if (image && route === "/api/v1/artifacts/resume-picture-id/versions/1") {
          return new Response(image, { headers: { "Content-Type": "image/png" } });
        }
        const answerRoute = /^\/api\/v1\/agents\/([^/]+)\/answers$/.exec(route);
        if (answerRoute)
          return Response.json({
            session_id: decodeURIComponent(answerRoute[1]!),
            since: new Date(services.now - 72 * HOUR).toISOString(),
            total: services.items.length,
            items: services.items,
          });
        if (route === "/api/v1/asks/open")
          return Response.json({
            session_id: "",
            as_of: new Date(services.now).toISOString(),
            opened_since: false,
            count: 0,
            waiting_on_human: 0,
            waiting_on_agent: 0,
            asks: [],
          });
        if (route === "/legion/v1/claims/owed")
          return Response.json({
            owes: services.owed,
            work: services.owed ? "the implementing phase of PROOF-2" : "",
          });
        if (route === "/legion/v1/claims/activity") return new Response(null, { status: 204 });
        const accept = /^\/api\/v1\/messages\/([^/]+)\/deliveries\/(\d+)\/accept$/.exec(route);
        if (accept) {
          services.effects.push({ path: route, body, tracePosition: traceLines() });
          const sent = services.sends.get(accept[1]!);
          if (!sent)
            return Response.json(
              { code: "NOT_FOUND", error: "no stored message" },
              { status: 404 }
            );
          const actor = body.actor;
          if (
            typeof actor !== "object" ||
            actor === null ||
            !("id" in actor) ||
            actor.id !== sent.sessionId
          ) {
            return Response.json(
              { code: "FORBIDDEN", error: "this delivery belongs to another addressed session" },
              { status: 403 }
            );
          }
          return Response.json({
            message_id: sent.id,
            body: sent.body,
            delivery: "steer",
            accepted_as: "user_turn",
            attempt: Number(accept[2]),
          });
        }
        if (
          /^\/api\/v1\/(?:messages|comments)\/[^/]+\/reply$/.test(route) ||
          route === "/api/v1/issues/PROOF-2/asks" ||
          route === "/v1/messages/publish"
        ) {
          services.effects.push({ path: route, body, tracePosition: traceLines() });
          if (route.endsWith("/asks"))
            return Response.json({
              id: "ask-proof",
              issue_key: "PROOF-2",
              question: body.question,
              urgency: "med",
              advice: {
                issue_status: "in_progress",
                session_writes_since_human: 0,
                your_open_asks: [],
              },
            });
          if (route === "/v1/messages/publish")
            return Response.json({
              event_id: "publish-proof",
              source: "agent",
              source_event_id: String(body.idempotency_key),
              topic: body.topic,
              dedupe_key: String(body.idempotency_key),
              issued_at: services.now,
              payload_summary: body.message,
              trace_id: "proof",
            });
          return Response.json({}, { status: 201 });
        }
        if (route.startsWith("/api/v1/projects/PROOF/artifacts/askgate-decisions-")) {
          return Response.json({ id: "proof-gate-record" });
        }
        if (route === "/api/v1/artifacts/proof-gate-record/edits") {
          return services.failGateRecord
            ? Response.json({ code: "FORBIDDEN", error: "fixture record refusal" }, { status: 403 })
            : Response.json({});
        }
        if (options.controller && route === "/healthz") return Response.json(controllerHealth);
        if (options.controller && route === "/legion/v1/claims/register") {
          return Response.json(controllerRegistration);
        }
        if (route.startsWith("/v1/roles/") && route !== "/v1/roles/set") {
          const role = decodeURIComponent(route.slice("/v1/roles/".length));
          const claim = services.wire.findLast(
            (request) => request.path === "/v1/roles/set" && request.body.role === role
          );
          if (!claim) return Response.json({ error: "no role holder", role }, { status: 404 });
          return Response.json({
            role,
            holder: claim.body.session_id,
            last_seen: services.now,
            state: "live",
            client_instance_id: claim.body.client_instance_id,
          });
        }
        if (
          route === "/v1/interests/subscribe" &&
          services.workflowRefusals > 0 &&
          Array.isArray(body.topics) &&
          body.topics.includes(
            githubDefaultBranchWorkflowSubject(
              "acme",
              "widgets",
              "nightly.yaml",
              "completed",
              "schedule"
            )
          )
        ) {
          services.workflowRefusals--;
          return Response.json(
            {
              error: "the project's repositories could not be read",
              reason: "repositories_unknown",
            },
            { status: 503 }
          );
        }
        if (route === "/v1/interests/subscribe")
          return Response.json({
            session_id: body.session_id,
            machine_id: "resume-machine",
            dir: path.join(root, "workspace"),
            topics: body.topics ?? [],
            delivery: consumerDelivery(String(body.session_id), {
              streamID: services.stream,
              gap: services.gap,
            }),
          });
        return undefined;
      },
      beforePrompts: async (rpc) => {
        await status(initialObservation, rpc);
        if (options.workflowRefusals) {
          await settled(
            "the initial controller's real watched-workflow retry to recover",
            until("the watched-workflow recovery notice", async () => {
              const { sessionFile } = rpcSessionState(
                (await rpc.command({ type: "get_state" })).data
              );
              if (sessionFile === undefined) return false;
              const text = options.storage
                ? await options.storage.read(sessionFile)
                : await readFile(sessionFile, "utf8");
              return writtenLines(text, "alive").some((line) => {
                const entry = JSON.parse(line);
                return (
                  entry.customType === "legion-watched-workflows" &&
                  String(entry.content).includes("at last")
                );
              });
            })
          );
        }
      },
    },
    options.cleanup
  );
  assertFixtureQuiet(initialObservation);
  if (options.legion !== false && !options.controller) {
    // The pane is a Legion role only once the daemon took its claim: registered, then ready.
    expect(
      pane.requests.some((request) => request.path === "/legion/v1/claims/register"),
      "the actual Legion claim must register"
    ).toBe(true);
    expect(
      pane.requests.some((request) => request.path === "/legion/v1/claims/ready"),
      "the actual Legion claim must report ready"
    ).toBe(true);
  }
  const connection = await connect({ servers: nats });
  if (typeof connection.getServer !== "function")
    throw new Error("the proof must run in its own Bun process with real nats, not a module mock");
  options.cleanup.push(() => connection.close());
  options.cleanup.push(async () => {
    services.gate.resolve();
    services.holdProvider?.resolve();
    services.holdSummary?.resolve();
  });
  const proof: Proof = {
    pane,
    connection,
    services,
    binary,
    entries,
    trace,
    traceLines,
    observations,
    driverOutput,
    output,
    observer,
    gateUrl,
    sequence: 0,
    life: 0,
    now: START,
    cleanup: options.cleanup,
    frames,
    activeLegion: options.legion !== false,
    controller: options.controller === true,
    requestStart: 0,
    relayAdmissions: 0,
  };
  await writeFile(
    path.join(output, "inputs.json"),
    JSON.stringify(
      {
        binary,
        binarySha256,
        source,
        integratedSource: required("LEGION_TEST_OMP_SOURCE_SHA"),
        compiledBuildEntry:
          options.binary === undefined
            ? "CROSS_TARGET=linux-x64 bun scripts/build-resume-host.ts"
            : "supplied control build",
        observerSha256: digest(await readFile(observer)),
        driverSha256: digest(await readFile(DRIVER)),
        envoy: entries.envoy,
        envoySha256: digest(await readFile(entries.envoy)),
        legion: entries.legion,
        legionSha256: digest(await readFile(entries.legion)),
        extensionsBefore: await Promise.all(
          (options.extensionsBefore ?? []).map(async (file) => ({
            file,
            sha256: digest(await readFile(file)),
          }))
        ),
        trace: options.trace !== false,
        gateUrl,
        answerWordsSha256: digest(ANSWER_WORDS),
        gateQuestionSha256: digest(GATE_QUESTION),
        answerCharacters: ANSWER_WORDS.length,
        gateCharacters: GATE_QUESTION.length,
        ...(image ? { imageFile, imageSha256: digest(image), imageBytes: image.byteLength } : {}),
        backend: options.storage ? "sql" : "file",
        seedTime: START,
        cap: RECORD_CAP,
      },
      null,
      2
    )
  );
  return proof;
}

export function answerAt(proof: Proof, label: string) {
  proof.services.items = [
    {
      ...ITEM,
      id: label,
      at: new Date(proof.now).toISOString(),
      text: `${label}\n${ANSWER_WORDS}`,
    },
  ];
}
export async function life(
  proof: Proof,
  run: (rpc: Rpc) => Promise<void>,
  options: {
    prepare?: boolean;
    partial?: boolean;
    fullAdmission?: boolean;
    idStart?: number;
    gate?: boolean;
    now?: number;
    /** Another build for this life: the transparency lanes' ordinary binary. */
    binary?: string;
    /** Flush, then kill the real child while its deliberately held provider call is still active. */
    crash?: boolean;
    /** Protocol v2 for this life alone, read through the host's own decoder (`rpcV2Transport`). */
    protocolV2?: RpcV2Transport;
  } = {}
) {
  proof.frames.length = 0;
  let observationBytes = (await stat(proof.observations)).size;
  const observations: ObserverRow[] = [];
  const observe = async () => {
    const end = (await stat(proof.observations)).size;
    // Every captured row keeps the host's exact counters: a missing recovery count fails here.
    const rows = await jsonLinesFrom<ObserverRow>(proof.observations, observationBytes, end);
    for (const row of rows) {
      observations.push(withHostHistoryCounts(row, `the observer's ${row.phase} row`));
    }
    observationBytes = end;
    return observations;
  };
  const traceBefore = proof.traceLines();
  const traceBytes = (await stat(proof.trace)).size;
  proof.life++;
  proof.services.responseLife = options.idStart ?? proof.life * 0x100000;
  proof.services.responseSequence = 0;
  proof.requestStart = proof.pane.requests.length;
  if (!proof.pane.requests.some((item) => item.path === "/v1/interests/subscribe")) {
    throw new Error("the fixture has no real listener registration");
  }
  await proof.pane.resume([], [], {
    killAfterCallback: options.crash,
    binary: options.binary,
    protocolV2: options.protocolV2,
    env: {
      OMP_TEST_RESUME_PREPARE_RECORD: options.prepare ? "1" : "0",
      OMP_TEST_PROOF_NOW: String(options.now ?? proof.now),
      OMP_TEST_PROOF_ID_START: String(options.idStart ?? proof.life * 0x100000),
      ...(options.gate ? { [RESUME_HOST_PREFIX_GATE]: proof.gateUrl } : {}),
    },
    beforePrompts: async (rpc) => {
      await status(proof, rpc);
      if (options.partial !== undefined || options.fullAdmission) await observe();
      if (options.partial !== undefined) assertObservation(observations, options.partial);
      if (options.fullAdmission) {
        const rows = observations;
        const row = rows.findLast((observation) => observation.phase === "status");
        expect(row, "the observer must acknowledge complete-history admission").toBeDefined();
        expect(row!.loaded).toBe(true);
        expect(row!.loads.partial + row!.loads.full).toBe(1);
        expect(row!.loads.full + row!.loads.history).toBe(1);
        expect(row!.loads.recovery).toBe(0);
        expect(row!.fences).toBe(0);
      }
      await run(rpc);
      if (!options.crash) {
        await idle(rpc);
        await status(proof, rpc);
      }
      await flush(proof, rpc);
    },
  });
  assertFixtureQuiet(proof);
  await observe();
  const trace: ResumeHostEvent[] = [];
  for (const event of await jsonLinesFrom<ResumeHostEvent>(proof.trace, traceBytes)) {
    trace.push(withHostHistoryCounts(event, `the host's ${event.event} event`));
  }
  return { observations, trace, traceOffset: traceBefore };
}
export function assertObservation(rows: readonly ObserverRow[], partial: boolean) {
  const statusRows = rows.filter((row) => row.phase === "status");
  expect(
    statusRows.length,
    "the last-loaded real observer must acknowledge startup"
  ).toBeGreaterThan(0);
  const row = statusRows.at(-1)!;
  expect(row.loaded, "normal startup must not complete older history").toBe(!partial);
  expect(row.loads.partial).toBe(partial ? 1 : 0);
  expect(row.loads.full).toBe(partial ? 0 : 1);
  expect(row.loads.history).toBe(0);
  expect(row.loads.recovery).toBe(0);
  expect(row.fences).toBe(0);
  expect(row.fallbacks).toEqual({});
  if (partial) expect(row.recordDigest).toBeString();
}
export function assertPartial(
  proof: Proof,
  trace: readonly ResumeHostEvent[],
  observations: readonly ObserverRow[]
) {
  const admission = trace.find((event) => event.event === "admission");
  expect(admission, "the SDK must report admission before startup handlers").toBeDefined();
  expect(admission!.loaded).toBe(false);
  const first = trace.findIndex((event) => event.event === "provider.request");
  expect(first, "the real provider boundary must be observed").toBeGreaterThan(-1);
  const measured = trace.slice(0, first + 1);
  for (const event of measured) {
    expect(event.fences, `${event.event}/${event.hook ?? ""} crossed a prefix fence`).toBe(0);
    expect(event.loaded).toBe(false);
    expect(event.loads.history).toBe(0);
    expect(event.loads.recovery).toBe(0);
    expect(event.fallbacks).toEqual({});
  }
  expect(
    measured.filter((event) => event.event === "read.begin" && event.operation === "prefix")
  ).toEqual([]);
  // Each actual entry by the path the host resolved it under: the driver and the observer are
  // other modules, so a match on a package name alone would not show the plugin ran.
  const modules = proof.activeLegion
    ? [proof.entries.envoy, proof.entries.legion]
    : [proof.entries.envoy];
  for (const module of modules) {
    const begun = measured.filter(
      (event) =>
        event.event === "hook.begin" && event.hook === "session_start" && event.extension === module
    );
    const ended = measured.filter(
      (event) =>
        event.event === "hook.end" && event.hook === "session_start" && event.extension === module
    );
    expect(begun.length, `${module} startup did not run`).toBe(1);
    expect(ended.length, `${module} startup did not settle before the first provider request`).toBe(
      1
    );
  }
  expect(
    measured.some(
      (event) =>
        event.event === "hook.end" &&
        event.hook === "before_agent_start" &&
        event.extension === proof.entries.envoy
    )
  ).toBe(true);
  expect(
    measured.some(
      (event) =>
        event.event === "hook.end" &&
        event.hook === "context" &&
        event.extension === proof.entries.envoy
    )
  ).toBe(true);
  expect(
    observations.some(
      (row) => row.phase === "before_provider_request" && !row.loaded && row.fences === 0
    )
  ).toBe(true);
}
export async function textOf(proof: Proof) {
  const session = await proof.pane.session();
  return proof.pane.storage.read(session.file);
}
export async function restore(proof: Proof, text: string) {
  const { file } = await proof.pane.session();
  await proof.pane.storage.write(file, text);
}
const SNAPSHOT_PATHS = ["state", "home/.local/state", "home/.omp/agent/dispatch"] as const;

/**
 * Copies the pane's private state into `<output>/<name>` and answers the reset that puts it back
 * before an arm: the plugins' state directories, and the session's artifact directory, the
 * transcript's path less `.jsonl`, where the host's `ArtifactManager` keeps `<id>.<tool>.log`.
 * A resumed host numbers its next artifact one past the highest id it finds there, so an arm that
 * started from the artifacts an earlier arm wrote would name its output `artifact://<n+1>` where
 * the earlier arm named `artifact://<n>`.
 */
export async function privateSnapshot(proof: Proof, name: string) {
  const copy = path.join(proof.output, name);
  await mkdir(copy, { recursive: true });
  const { file } = await proof.pane.session();
  if (!file.endsWith(".jsonl"))
    throw new Error(`the host's session file ${file} names no artifact directory`);
  const parts: [live: string, kept: string][] = [
    ...SNAPSHOT_PATHS.map((part): [string, string] => [path.join(proof.pane.root, part), part]),
    [file.slice(0, -".jsonl".length), "session-artifacts"],
  ];
  for (const [live, kept] of parts) {
    try {
      await cp(live, path.join(copy, kept), { recursive: true });
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
    }
  }
  return async () => {
    for (const [live, kept] of parts) {
      await rm(live, { recursive: true, force: true });
      try {
        await cp(path.join(copy, kept), live, { recursive: true });
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
      }
    }
  };
}
export async function seedBytes(proof: Proof, bytes: number) {
  // Measure display text, not backend stored bytes: SQL can project a title slot of a different size.
  let size = Buffer.byteLength(await textOf(proof));
  while (size < bytes) {
    await life(proof, async (rpc) => {
      for (let index = 0; index < 8; index++) {
        await clock(proof, rpc, proof.now + 1_000);
        await prompt(proof, rpc, `Archive evidence ${size}:${index}\n${ANSWER_WORDS.repeat(12)}`);
        if (index % 2 === 1) {
          await rpc.command({
            type: "compact",
            customInstructions: "Preserve the current task and decisions.",
          });
        }
      }
    });
    size = Buffer.byteLength(await textOf(proof));
    releaseRecordings(proof);
  }
}

export interface CompactionRow {
  fixture: string;
  hour: number;
  compaction: string;
  admitted: boolean;
  bytes: number;
  compressedStateBytes: number;
  idSet: boolean;
  carryDigest: string;
  reducerDigest: string;
  firstKeptId: string;
  witnesses: Record<string, string[]>;
  /** The complete production-encoded record, including base64 states and the id-set metadata. */
  encodedRecord: string;
}
/** The newest compaction's actual record as the host wrote it. Its production size is the UTF-8
 * length of `JSON.stringify` of the record: the host caps the same text when it builds the record
 * (`jsonBytes` of `stringifyDeepJson`, resume-record.ts) and when a resume reads it back
 * (`findTailCut`), and a parse and a stringify of what the host stringified gives its bytes back. */
export function compactionRow(
  text: string,
  hour: number,
  witnesses: Record<string, string[]>,
  entries = records(text)
): CompactionRow {
  const compact = entries.findLast((entry) => entry.type === "compaction");
  expect(compact, "every scheduled compaction must be present").toBeDefined();
  const record = compact!.resume as
    | {
        ids?: object;
        carried: { entry: { id: string } }[];
        reducers: { digest: string; states: Record<string, string> };
      }
    | undefined;
  expect(
    record,
    "a missing or oversized record is a failed sample, never a skipped sample"
  ).toBeDefined();
  const encodedRecord = JSON.stringify(record);
  const bytes = Buffer.byteLength(encodedRecord, "utf8");
  expect(bytes).toBeLessThan(RECORD_CAP);
  expect(record!.ids, "a record written without its id set reads in full at resume").toBeDefined();
  const carried = new Set(record!.carried.map((item) => item.entry.id));
  for (const [family, ids] of Object.entries(witnesses)) {
    expect(ids.length, `producer family ${family} produced no pre-cut witness`).toBeGreaterThan(0);
    for (const id of ids)
      expect(carried.has(id), `raw ${family} prefix body ${id} was carried`).toBe(false);
  }
  return {
    fixture: digest(text),
    hour,
    compaction: String(compact!.id),
    admitted: false,
    bytes,
    encodedRecord,
    compressedStateBytes: Object.values(record!.reducers.states).reduce(
      (sum, state) => sum + Buffer.from(state, "base64").byteLength,
      0
    ),
    idSet: record!.ids !== undefined,
    carryDigest: digest(JSON.stringify(record!.carried)),
    reducerDigest: record!.reducers.digest,
    firstKeptId: String(compact!.firstKeptEntryId),
    witnesses,
  };
}
// This inventory comes from the actual writer paths in envoy.ts/legion.ts, not their declaration
// arrays. Each scenario separately requires its transport/model effect before collecting ids.
export const PRODUCERS = {
  managed: ["legion-managed-session"],
  role: ["envoy-role-claim"],
  handled: ["envoy-dispatch-handled-attempt"],
  command: ["envoy-dispatch-command-receipt"],
  card: ["envoy-message", "envoy-card-delivered"],
  replay: ["envoy-replay-delivered", "envoy-replay-state"],
  consumer: ["envoy-consumer-state"],
  notice: ["envoy-replay-notice"],
  answers: ["envoy-answers-sent"],
  gate: ["advisor-gate"],
  gateRecord: ["advisor-gate-record"],
  phase: ["legion-phase-stall"],
  workspace: ["legion-workspace-recreated"],
  askReminder: ["dispatch-ask-reminder"],
  phaseReminder: ["legion-phase-reminder"],
  restart: ["legion-stall-restart"],
  stall: ["legion-stall-watch"],
  workflows: ["legion-watched-workflows"],
} as const;
export function witnessesOf(
  text: string,
  families: readonly (keyof typeof PRODUCERS)[],
  all = records(text)
) {
  const compaction = all.findLast((entry) => entry.type === "compaction");
  if (!compaction) throw new Error("producer witnesses need an actual compaction");
  const cut =
    compaction.firstKeptEntryId === ""
      ? all.indexOf(compaction)
      : all.findIndex((entry) => entry.id === compaction.firstKeptEntryId);
  if (cut < 0) throw new Error("the actual compaction names no retained entry in its source file");
  const entries = all.slice(0, cut);
  return Object.fromEntries(
    families.map((family) => {
      const ids: string[] = [];
      for (const kind of PRODUCERS[family]) {
        const produced = entries.filter((entry) => entry.customType === kind);
        expect(
          produced.length,
          `${family}: the actual ${kind} writer produced no pre-cut witness`
        ).toBeGreaterThan(0);
        for (const entry of produced) ids.push(String(entry.id));
      }
      return [family, ids];
    })
  );
}
export async function compare(
  proof: Proof,
  label: string,
  run: (rpc: Rpc) => Promise<void> = (rpc) =>
    prompt(proof, rpc, "Read the restored state without repeating prior work.")
) {
  const fixture = await textOf(proof);
  const previousCompaction = records(fixture).findLast((entry) => entry.type === "compaction");
  if (!previousCompaction || typeof previousCompaction.firstKeptEntryId !== "string") {
    throw new Error(
      "an independent record-build comparison needs the actual compaction's kept entry id"
    );
  }
  // An empty keep id ended the original prefix at this compaction. Use its concrete boundary
  // for the new builds so neither folds its comparison life's replies or timing state.
  const keep =
    previousCompaction.firstKeptEntryId === ""
      ? String(previousCompaction.id)
      : previousCompaction.firstKeptEntryId;
  const runAndBuild = async (rpc: Rpc) => {
    await run(rpc);
    // The partial arm composes the actual previous record; the no-record full arm has to fold
    // the original prefix from init. Both builds use the real appendCompaction path once.
    await cut(proof, rpc, keep);
  };
  // Owned generated input, not a live session: retain the exact prefix witnesses and record so
  // the measured partial manager never has to be opened again to inspect their raw bodies.
  const inputFile = path.join(proof.output, `${label}-input.jsonl`);
  await writeFile(inputFile, fixture);
  const resetPrivate = await privateSnapshot(proof, `${label}-private`);
  const saved = {
    now: proof.now,
    stream: proof.services.stream,
    gap: proof.services.gap,
    topics: [...proof.services.topics],
    sequence: proof.sequence,
  };
  const requestStart = proof.pane.requests.length;
  const effectStart = proof.services.effects.length;
  const partial = await life(proof, runAndBuild, {
    partial: true,
    idStart: 0x70000000,
    now: saved.now,
  });
  assertPartial(proof, partial.trace, partial.observations);
  for (const observation of partial.observations) {
    expect(observation.loaded).toBe(false);
    expect(observation.fences).toBe(0);
    expect(observation.loads.history).toBe(0);
    expect(observation.loads.recovery).toBe(0);
  }
  const partialBuiltRecord = records(await textOf(proof)).findLast(
    (entry) => entry.type === "compaction"
  )?.resume;
  expect(
    partialBuiltRecord,
    "the real partial manager must produce its composed record"
  ).toBeDefined();
  const partialRequests = proof.pane.requests.slice(requestStart);
  const partialEffects = proof.services.effects
    .slice(effectStart)
    .map(({ path, body }) => ({ path, body }));
  const restored = restorationEffects(partialRequests);
  if (proof.pane.requests.some((request) => request.path === "/legion/v1/claims/register")) {
    expect(partialRequests.some((request) => request.path === "/legion/v1/claims/register")).toBe(
      true
    );
    expect(partialRequests.some((request) => request.path === "/legion/v1/claims/ready")).toBe(
      true
    );
  }
  const requests = partialRequests.filter((request) => request.path === "/anthropic/v1/messages");
  expect(requests.length).toBeGreaterThan(0);
  const fullInput = withoutResume(fixture);
  await restore(proof, fullInput);
  await resetPrivate();
  Object.assign(proof.services, {
    now: saved.now,
    stream: saved.stream,
    gap: saved.gap,
    topics: saved.topics,
  });
  proof.now = saved.now;
  proof.sequence = saved.sequence;
  const fullStart = proof.pane.requests.length;
  const fullEffectsStart = proof.services.effects.length;
  const fullWireStart = proof.services.wire.length;
  const full = await life(proof, runAndBuild, {
    partial: false,
    idStart: 0x70000000,
    now: saved.now,
  });
  const fullBuiltRecord = records(await textOf(proof)).findLast(
    (entry) => entry.type === "compaction"
  )?.resume;
  expect(
    fullBuiltRecord,
    "the real full manager must build a record from the original entries"
  ).toBeDefined();
  const composedRecord = JSON.stringify(partialBuiltRecord);
  const fullRecord = JSON.stringify(fullBuiltRecord);
  // A failed equality's message cuts long strings, the encoded reducer states among them, so
  // both complete records are kept, as written, before the assertion fails.
  if (composedRecord !== fullRecord) {
    await writeFile(path.join(proof.output, `${label}-composed-record.json`), composedRecord);
    await writeFile(path.join(proof.output, `${label}-full-record.json`), fullRecord);
  }
  expect(composedRecord, "composed and independent from-full production records differ").toBe(
    fullRecord
  );
  expect(full.trace.find((event) => event.event === "admission")?.loaded).toBe(true);
  const fullCoverage = assertStoredCoverage(
    full.trace,
    (await proof.pane.session()).file,
    Buffer.byteLength(fullInput, "utf8")
  );
  const fullStartupEffects = assertEffectsAfterAdmission(
    proof.services.wire.slice(fullWireStart),
    full.traceOffset + fullCoverage.admission + 1
  );
  expect(
    proof.pane.requests
      .slice(fullStart)
      .filter((request) => request.path === "/anthropic/v1/messages")
  ).toEqual(requests);
  expect(
    proof.services.effects.slice(fullEffectsStart).map(({ path, body }) => ({ path, body }))
  ).toEqual(partialEffects);
  expect(restorationEffects(proof.pane.requests.slice(fullStart))).toEqual(restored);
  const startupHooks = (events: readonly ResumeHostEvent[]) =>
    events
      .filter((event) => event.event === "hook.begin" && event.hook === "session_start")
      .map((event) => event.extension);
  expect(startupHooks(partial.trace)).toEqual(startupHooks(full.trace));
  await writeFile(
    path.join(proof.output, `${label}-comparison.json`),
    JSON.stringify(
      {
        fixture: digest(fixture),
        inputFile,
        partial,
        full,
        fullCoverage,
        fullStartupEffects,
        requests,
        effects: partialEffects,
        restoration: restored,
        partialBuiltRecord,
        fullBuiltRecord,
      },
      null,
      2
    )
  );
  await restore(proof, fixture);
  await resetPrivate();
  proof.now = saved.now;
  proof.sequence = saved.sequence;
}

/** Hash all source inputs that the entries resolve inside this workspace. */
export async function sourceManifest(root: string) {
  const files: Record<string, string> = {};
  const visit = async (directory: string): Promise<string[]> => {
    const found: string[] = [];
    for (const file of await readdir(directory, { withFileTypes: true })) {
      const absolute = path.join(directory, file.name);
      if (file.isDirectory()) {
        if (!["node_modules", "dist", ".git"].includes(file.name))
          found.push(...(await visit(absolute)));
      } else if (
        file.isFile() &&
        /\.(ts|md|json)$/.test(file.name) &&
        !file.name.endsWith(".test.ts")
      ) {
        found.push(absolute);
      }
    }
    return found;
  };
  const paths = (
    await Promise.all(
      ["pi-envoy", "pi-legion", "pi-shared", "envoy-client", "contracts"].map((name) =>
        visit(path.join(root, "packages", name))
      )
    )
  ).flat();
  // Keep traversal/key order and at most four streaming hashes in flight.
  for (let at = 0; at < paths.length; at += 4) {
    const batch = paths.slice(at, at + 4);
    const hashes = await Promise.all(batch.map(fileDigest));
    for (const [index, file] of batch.entries()) files[path.relative(root, file)] = hashes[index]!;
  }
  return files;
}

export async function compact(proof: Proof, rpc: Rpc) {
  const before = proof.pane.requests.length;
  await rpc.command({
    type: "compact",
    customInstructions: "Keep the current task and exact decisions. Do not invent completed work.",
  });
  await idle(rpc);
  expect(
    proof.pane.requests.slice(before).some(isSummarization),
    "the real compaction must reach its summarizer"
  ).toBe(true);
}

export async function prepareRecord(proof: Proof) {
  const { observations: rows } = await life(proof, async () => {}, { prepare: true });
  const prepared = rows.findLast((row) => row.phase === "prepared");
  expect(
    prepared?.recordDigest,
    "the real observer must prepare through appendCompaction"
  ).toBeString();
  return prepared!.recordDigest;
}

/** Actual listener effects, excluding only per-process liveness metadata (port, epoch and
 * connection instance). Restored roles, ownership, topics and resume points must match exactly. */
export function restorationEffects(requests: readonly Request[]) {
  return requests
    .filter((request) =>
      ["/v1/roles/set", "/v1/interests/subscribe", "/v1/interests/unsubscribe"].includes(
        request.path
      )
    )
    .map(({ path, body }) => {
      const delivery = body.delivery;
      const resume =
        typeof delivery === "object" && delivery !== null && "resume" in delivery
          ? delivery.resume
          : undefined;
      return {
        path,
        session: body.session_id,
        role: body.role,
        topics: body.topics,
        soft: body.soft,
        previous: body.previous_session_id,
        selfSubscribed: body.self_subscribed,
        resume,
      };
    });
}

async function providerSaw(proof: Proof, from: number, text: string) {
  const needle = JSON.stringify(text).slice(1, -1);
  let cursor = from;
  await settled(
    "the actual provider to receive the delivered input",
    until("the delivered input in a real provider request", () => {
      while (cursor < proof.pane.requests.length) {
        const request = proof.pane.requests[cursor++]!;
        if (
          request.path === "/anthropic/v1/messages" &&
          !isSummarization(request) &&
          !isSelfCheck(request) &&
          JSON.stringify(request.body.messages).includes(needle)
        )
          return true;
      }
      return false;
    })
  );
}

export function gateWitnesses(proof: Proof) {
  const requests = proof.pane.requests.filter(
    (request) => request.path === "/anthropic/v1/messages"
  );
  return {
    charter: requests.filter((request) =>
      JSON.stringify(request.body.system ?? null).includes(CHARTER_OPENING)
    ),
    rules: requests.filter((request) =>
      JSON.stringify(request.body.system ?? null).includes(RULES_OPENING)
    ),
  };
}

/** The transcript and trace remain durable; discard only already-consumed in-memory wire copies. */
export function releaseRecordings(proof: Proof) {
  const registration = proof.pane.requests.findLast(
    (request) => request.path === "/v1/interests/subscribe"
  );
  if (!registration) throw new Error("the actual host supplied no consumer registration");
  proof.pane.requests.splice(0, proof.pane.requests.length, registration);
  proof.services.effects.length = 0;
  proof.services.wire.length = 0;
  proof.frames.length = 0;
}

/** Grow the intentionally old-cut SQL fixture without repeated ever-larger provider requests.
 * These are accepted person shell commands, subprocess output, command receipts
 * and host transcript writes. No manager, entry, reducer result or I/O counter is supplied. */
export async function appendShellBytes(proof: Proof, bytes: number) {
  const input = ANSWER_WORDS.repeat(
    Math.max(1, Math.floor((SHELL_OUTPUT_MAX - 512) / ANSWER_WORDS.length))
  );
  expect(input.length).toBeLessThan(SHELL_OUTPUT_MAX);
  await writeFile(path.join(proof.pane.workspace, "resume-padding.txt"), input);
  await writeFile(
    path.join(proof.output, "padding-input.json"),
    JSON.stringify(
      {
        sha256: digest(input),
        bytes: Buffer.byteLength(input),
        command: "!cat resume-padding.txt",
      },
      null,
      2
    )
  );
  let size = Buffer.byteLength(await textOf(proof));
  while (size < bytes) {
    const previous = size;
    await life(proof, async (rpc) => {
      for (let index = 0; index < 64; index++) {
        await clock(proof, rpc, proof.now + 1_000);
        const sent = await send(
          proof,
          rpc,
          `old-cut-padding-${size}-${index}`,
          "!cat resume-padding.txt"
        );
        const reply = proof.services.effects.findLast(
          (effect) =>
            effect.path.includes(`/messages/${sent.id}/`) && effect.path.endsWith("/reply")
        );
        expect(reply, "the actual command must be answered by the real producer").toBeDefined();
        expect(reply!.body.body).toContain(input);
      }
    });
    size = Buffer.byteLength(await textOf(proof));
    expect(size, "the actual command producer must append its complete output").toBeGreaterThan(
      previous
    );
    releaseRecordings(proof);
  }
}

/** Independent full-file oracle for the old reachable workspace notices. Called before the
 * measured life; it follows actual parent links and the actual newest active compaction cut. */
export function reachableWorkspaceIds(text: string) {
  const all = records(text).filter(
    (entry) => entry.type !== "session" && typeof entry.id === "string"
  );
  const byId = new Map(all.map((entry) => [entry.id, entry]));
  const newest = all.at(-1);
  let id = newest?.activeLeafId === undefined ? newest?.id : newest.activeLeafId;
  const reverse: Record<string, unknown>[] = [];
  const seen = new Set<unknown>();
  while (id !== null && id !== undefined) {
    if (seen.has(id)) throw new Error("the actual fixture has cyclic parent links");
    seen.add(id);
    const entry = byId.get(id);
    if (!entry) throw new Error("the actual fixture has a missing active parent");
    reverse.push(entry);
    id = entry.parentId;
  }
  const branch = reverse.reverse();
  const compaction = branch.findLastIndex((entry) => entry.type === "compaction");
  let cut = 0;
  if (compaction >= 0) {
    const kept = branch[compaction]!.firstKeptEntryId;
    cut = kept === "" ? compaction : branch.findIndex((entry) => entry.id === kept);
    if (cut < 0) throw new Error("the actual active compaction names no retained entry");
  }
  return branch.slice(cut).flatMap((entry) => {
    if (entry.customType !== "legion-workspace-recreated") return [];
    const details = entry.details;
    if (
      typeof details !== "object" ||
      details === null ||
      !("id" in details) ||
      typeof details.id !== "string"
    )
      throw new Error("the actual notice producer wrote no process id");
    return [details.id];
  });
}
