/**
 * After a tool call that can write in a virtual workspace, ask vwsd on record.sock to save off
 * the pod and wait up to 2 s (spec R4.1); the tool result states the answer. Without a working
 * save service the tool result says that nothing is saved off the pod.
 * The messages are those of vws.proto beside this file, a byte copy of lattice's
 * proto/lattice/vws/v1/vws.proto; vws-save.test.ts holds this encoding to protobuf-go's.
 */
import { connect } from "node:net";

/** vwsd's record socket in a virtual pod. */
export const RECORD_SOCKET = "/vws/run/record.sock";
/** Where vwsd mounts virtual workspaces; a workspace elsewhere is a checkout, which saves nothing. */
const WORKSPACES_ROOT = "/vws/workspaces/";
/** How long a tool call waits for its save (R4.1) before vwsd reports what is still pending. */
export const SAVE_WAIT_MS = 2000;
export const FINAL_SAVE_WAIT_MS = 120_000;
// omp stops waiting for a session_shutdown handler after 2 s (SESSION_SHUTDOWN_HANDLER_TIMEOUT_MS
// in its extension runner). The status read (up to 500 ms), the final save's reply and the daemon
// report share FINAL_SAVE_BUDGET_MS, which leaves the handler's cleanup inside that limit. The
// request still asks vwsd to wait FINAL_SAVE_WAIT_MS for the save; the plugin stops waiting sooner.
export const FINAL_SAVE_BUDGET_MS = 1_800;
const FINAL_SAVE_REPLY_MS = 1_000;
/** The least of the budget left for the daemon report after the final save's reply. */
const FINAL_REPORT_RESERVE_MS = 600;
/** The least reply wait: a late final save request still gets time to connect and reach vwsd. */
const FINAL_SAVE_SEND_MS = 100;
const MAX_REPLY_BYTES = 256 << 20; // vwsd's record socket answer limit

/** The tools that only read: a read causes no save (R4.1). Every other tool can write. */
const READ_ONLY_TOOLS: Record<string, true> = {
  read: true,
  grep: true,
  glob: true,
  find: true,
  ls: true,
  web_search: true,
  wait: true,
};

/**
 * The lsp actions that only read: omp's LSP_READONLY_ACTIONS, in
 * packages/coding-agent/src/lsp/servers.ts of the pinned oh-my-pi. omp's lsp tool counts every
 * other action as one that can write; rename, rename_file, code_actions and request can edit files.
 */
const LSP_READ_ONLY_ACTIONS: Record<string, true> = {
  diagnostics: true,
  definition: true,
  type_definition: true,
  implementation: true,
  references: true,
  hover: true,
  symbols: true,
  status: true,
  capabilities: true,
};

export function canWrite(toolName: string, input: Readonly<Record<string, unknown>>): boolean {
  if (toolName !== "lsp") return READ_ONLY_TOOLS[toolName] !== true;
  const action = typeof input.action === "string" ? input.action.toLowerCase() : "";
  return LSP_READ_ONLY_ACTIONS[action] !== true;
}

/** The virtual workspace the session works in, or undefined in a checkout. */
export function virtualWorkspace(env: Record<string, string | undefined>): string | undefined {
  const workspace = env.LEGION_WORKSPACE;
  return workspace?.startsWith(WORKSPACES_ROOT) ? workspace : undefined;
}

export interface SaveRequest {
  sessionId: string;
  toolCallId: string;
  waitMs: number;
  workspacePath: string;
  shutdown?: boolean;
  reportProgress?: boolean;
}

export type SaveState = "local" | "stored" | "recorded" | "superseded";

export interface SaveAnswer {
  state: SaveState;
  /** Why a save is local: vwsd's error, or no answer in time. */
  error?: string;
  notCaptured: string[];
  scratchNotSaved: boolean;
  uncovered: string[];
  unsavedSinceMs?: number;
  pendingReason?: string;
  scratchPending?: boolean;
}

export function hasWorkspaceOmissions(answer: SaveAnswer): boolean {
  return answer.notCaptured.length !== 0 || answer.uncovered.length !== 0;
}

const textEncoder = new TextEncoder();
const textDecoder = new TextDecoder();

function varint(out: number[], value: number): void {
  let v = value;
  while (v >= 0x80) {
    out.push((v & 0x7f) | 0x80);
    v = Math.floor(v / 128);
  }
  out.push(v);
}

/** One length-delimited field: its key (field << 3 | 2), its length and its bytes. */
function bytesField(out: number[], field: number, value: Uint8Array): void {
  varint(out, (field << 3) | 2);
  varint(out, value.length);
  for (const b of value) out.push(b);
}

/** `Envelope{request: Request{session_id, save: SaveRequest{...}}}`, behind its 4-byte length. */
export function encodeSaveRequest(r: SaveRequest): Uint8Array {
  const save: number[] = [];
  varint(save, (1 << 3) | 0);
  varint(save, r.shutdown ? 4 : 1); // SHUTDOWN or TOOL_CALL
  bytesField(save, 2, textEncoder.encode(r.sessionId));
  bytesField(save, 3, textEncoder.encode(r.toolCallId));
  varint(save, (4 << 3) | 0);
  varint(save, r.waitMs);
  bytesField(save, 5, textEncoder.encode(r.workspacePath));
  if (r.reportProgress) {
    varint(save, 6 << 3);
    varint(save, 1);
  }
  return encodeRequest(r.sessionId, 10, save);
}

function encodeRequest(sessionId: string, member: number, body: number[]): Uint8Array {
  const request: number[] = [];
  bytesField(request, 15, textEncoder.encode(sessionId));
  bytesField(request, member, Uint8Array.from(body));
  const envelope: number[] = [];
  bytesField(envelope, 1, Uint8Array.from(request));
  const frame = new Uint8Array(4 + envelope.length);
  new DataView(frame.buffer).setUint32(0, envelope.length);
  frame.set(envelope, 4);
  return frame;
}

/** The fields of one protobuf message, in order: each a varint or a length-delimited value. */
function* fields(body: Uint8Array): Generator<[number, number | Uint8Array]> {
  let at = 0;
  const read = (): number => {
    let value = 0;
    let scale = 1;
    for (;;) {
      if (at >= body.length) throw new Error("truncated protobuf varint");
      const b = body[at++];
      value += (b & 0x7f) * scale;
      if (b < 0x80) return value;
      scale *= 128;
    }
  };
  while (at < body.length) {
    const key = read();
    const field = Math.floor(key / 8);
    switch (key & 7) {
      case 0:
        yield [field, read()];
        break;
      case 2: {
        const length = read();
        if (at + length > body.length) throw new Error("truncated protobuf field");
        yield [field, body.subarray(at, at + length)];
        at += length;
        break;
      }
      default:
        throw new Error(`protobuf wire type ${key & 7} is not one vws.proto uses`);
    }
  }
}

const STATES: Record<number, SaveState> = {
  1: "local",
  2: "stored",
  3: "recorded",
  4: "superseded",
};
const ERROR_CODES: Record<number, string> = {
  1: "PERMISSION",
  2: "BUSY",
  3: "UNAVAILABLE",
  4: "INVALID",
  5: "INTERNAL",
};

/** Reads vwsd's answer: an Envelope holding Response.save (SaveResult) or an Error. */
export function decodeSaveAnswer(envelope: Uint8Array): SaveAnswer {
  const answer: SaveAnswer = {
    state: "local",
    notCaptured: [],
    scratchNotSaved: false,
    uncovered: [],
  };
  for (const [field, value] of fields(envelope)) {
    if (!(value instanceof Uint8Array)) continue;
    if (field === 3) {
      let code = "CODE_UNSPECIFIED";
      let message = "";
      for (const [f, v] of fields(value)) {
        if (f === 1 && typeof v === "number") code = ERROR_CODES[v] ?? String(v);
        if (f === 2 && v instanceof Uint8Array) message = textDecoder.decode(v);
      }
      answer.error = `${code}: ${message}`;
      return answer;
    }
    if (field !== 2) continue;
    for (const [member, result] of fields(value)) {
      if (member !== 10 || !(result instanceof Uint8Array)) continue;
      for (const [f, v] of fields(result)) {
        if (f === 1 && typeof v === "number") answer.state = STATES[v] ?? "local";
        if (f === 4 && v instanceof Uint8Array) answer.notCaptured.push(textDecoder.decode(v));
        if (f === 5 && typeof v === "number") answer.scratchNotSaved = v !== 0;
        if (f === 6 && v instanceof Uint8Array) answer.uncovered.push(textDecoder.decode(v));
        if (f === 7 && typeof v === "number" && v > 0 && v <= 8.64e15) answer.unsavedSinceMs = v;
        if (f === 8 && v instanceof Uint8Array) answer.pendingReason = textDecoder.decode(v);
        if (f === 9 && typeof v === "number") answer.scratchPending = v !== 0;
      }
      return answer;
    }
  }
  answer.error = "vwsd's answer held no save result";
  return answer;
}

/** The line the tool result carries: the state, and each thing that is not off the pod. */
export function saveLine(a: SaveAnswer): string {
  const parts = [a.error ? `save: ${a.state} (${a.error})` : `save: ${a.state}`];
  if (a.state === "superseded")
    parts.push("a newer pod holds this workspace. Work here can no longer be saved");
  if (a.unsavedSinceMs !== undefined) {
    parts.push(
      `workspace changes since ${new Date(a.unsavedSinceMs).toISOString()} remain on this pod`
    );
  }
  if (a.pendingReason) parts.push(a.pendingReason);
  if (a.scratchPending) parts.push("scratch changes are pending");
  if (a.notCaptured.length > 0)
    parts.push(`not captured (changed while read): ${a.notCaptured.join(", ")}`);
  if (a.uncovered.length > 0) parts.push(`not covered in time: ${a.uncovered.join(", ")}`);
  if (a.scratchNotSaved) parts.push("the scratch directory was not saved");
  return parts.join("; ");
}

/**
 * Sends one save on socket and answers vwsd's answer, or a local save naming why when vwsd does
 * not answer within deadlineMs or cannot be reached. It never throws: a save that fails leaves the
 * work on the pod, and the tool result says so.
 */
export async function requestSave(
  socket: string,
  r: SaveRequest,
  deadlineMs: number
): Promise<SaveAnswer> {
  try {
    return decodeSaveAnswer(await exchange(socket, encodeSaveRequest(r), deadlineMs));
  } catch (error) {
    return {
      state: "local",
      error: error instanceof Error ? error.message : String(error),
      notCaptured: [],
      scratchNotSaved: false,
      uncovered: [],
    };
  }
}

export async function saveAvailability(
  socket: string,
  sessionId: string,
  workspacePath: string
): Promise<boolean | undefined> {
  const status: number[] = [];
  bytesField(status, 2, textEncoder.encode(workspacePath));
  try {
    const reply = await exchange(socket, encodeRequest(sessionId, 1, status), 500);
    for (const [field, response] of fields(reply)) {
      if (field !== 2 || !(response instanceof Uint8Array)) continue;
      for (const [member, result] of fields(response)) {
        if (member !== 1 || !(result instanceof Uint8Array)) continue;
        for (const [key, value] of fields(result)) {
          if (key === 7 && typeof value === "number") return value !== 0;
        }
      }
    }
    return undefined;
  } catch {
    return undefined;
  }
}

/** Why nothing is saved: saves are off (false), or no save service answered (undefined). */
function noSaveLine(enabled: false | undefined): string {
  const why =
    enabled === false ? "saves are off in this pod" : "no save service answered in this pod";
  return `save: local (${why}); nothing is saved off the pod`;
}

/** The saves of one virtual workspace. Each call that can write waits for its own save. */
export class WorkspaceSaves {
  private checking?: Promise<boolean | undefined>;
  private availability?: boolean;

  constructor(
    private readonly socket: string,
    private readonly workspacePath: string
  ) {}

  check(sessionId: string): Promise<boolean | undefined> {
    if (this.availability === true) return Promise.resolve(true);
    this.checking ??= saveAvailability(this.socket, sessionId, this.workspacePath).then(
      (enabled) => {
        this.availability = enabled;
        this.checking = undefined;
        return enabled;
      }
    );
    return this.checking;
  }

  /**
   * The tool result's line for a call that can write. A status read this call had to make counts
   * against SAVE_WAIT_MS, so the call waits at most SAVE_WAIT_MS + 500 ms in all.
   */
  async wrote(sessionId: string, toolCallId: string): Promise<string> {
    const probed = this.availability !== true;
    const started = performance.now();
    const enabled = await this.check(sessionId);
    if (enabled !== true) return noSaveLine(enabled);
    // performance.now() does not move when the wall clock steps, so the status read always counts
    // against SAVE_WAIT_MS; the wait vwsd gets is whole ms and never above SAVE_WAIT_MS.
    const left = Math.floor(SAVE_WAIT_MS - (performance.now() - started));
    const waitMs = probed ? Math.min(SAVE_WAIT_MS, Math.max(1, left)) : SAVE_WAIT_MS;
    const answer = await requestSave(
      this.socket,
      {
        sessionId,
        toolCallId,
        waitMs,
        workspacePath: this.workspacePath,
        reportProgress: true,
      },
      waitMs + 500
    );
    return saveLine(answer);
  }

  /**
   * Shutdown's save, or undefined where no working save service could take it. It waits for the
   * reply only until FINAL_REPORT_RESERVE_MS before deadline (`performance.now()` ms, which a wall
   * clock step cannot move), so the daemon report fits.
   */
  async finalSave(sessionId: string, deadline: number): Promise<SaveAnswer | undefined> {
    if ((await this.check(sessionId)) !== true) return undefined;
    const replyMs = Math.min(
      FINAL_SAVE_REPLY_MS,
      deadline - FINAL_REPORT_RESERVE_MS - performance.now()
    );
    return requestSave(
      this.socket,
      {
        sessionId,
        toolCallId: "",
        waitMs: FINAL_SAVE_WAIT_MS,
        workspacePath: this.workspacePath,
        shutdown: true,
        reportProgress: true,
      },
      Math.max(FINAL_SAVE_SEND_MS, replyMs)
    );
  }
}

function exchange(socket: string, request: Uint8Array, deadlineMs: number): Promise<Uint8Array> {
  const { promise, resolve, reject } = Promise.withResolvers<Uint8Array>();
  const conn = connect(socket);
  let header = Buffer.alloc(0);
  let length: number | undefined;
  let received = 0;
  const chunks: Buffer[] = [];
  const timer = setTimeout(() => fail(`no answer from vwsd within ${deadlineMs} ms`), deadlineMs);
  function fail(reason: string): void {
    clearTimeout(timer);
    reject(new Error(reason));
    conn.destroy();
  }
  conn.once("connect", () => conn.write(request));
  conn.on("data", (chunk) => {
    let bytes = Buffer.from(chunk as Uint8Array);
    if (length === undefined) {
      const take = Math.min(4 - header.length, bytes.length);
      header = Buffer.concat([header, bytes.subarray(0, take)]);
      if (header.length < 4) return;
      length = header.readUInt32BE(0);
      if (length > MAX_REPLY_BYTES) {
        fail("vwsd's answer exceeds the record socket frame bound");
        return;
      }
      bytes = bytes.subarray(take);
    }
    const body = bytes.subarray(0, length - received);
    chunks.push(body);
    received += body.length;
    if (received < length) return;
    clearTimeout(timer);
    resolve(Buffer.concat(chunks, received));
    conn.destroy();
  });
  conn.on("error", (error) => fail(`vwsd: ${error.message}`));
  conn.once("close", () => fail("vwsd closed the socket before it answered"));
  return promise;
}
