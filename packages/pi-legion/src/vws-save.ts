/**
 * Legion's save hook (lattice's K4 member 10, spec R4.1): after a tool call that can write in a
 * virtual workspace, ask vwsd on record.sock to save the workspace off the pod, wait up to 2 s, and
 * tell the agent in the tool result what the save reached: `recorded` (the workspace's head row
 * names the snapshot), `stored`, `local` (only on the pod) or `superseded` (a newer pod holds the
 * workspace). The messages are those of vws.proto beside this file, a byte copy of lattice's
 * proto/lattice/vws/v1/vws.proto; vws-save.test.ts holds this encoding to protobuf-go's.
 */
import { connect } from "node:net";

/** vwsd's record socket in a virtual pod. */
export const RECORD_SOCKET = "/vws/run/record.sock";
/** Where vwsd mounts virtual workspaces; a workspace elsewhere is a checkout, which saves nothing. */
const WORKSPACES_ROOT = "/vws/workspaces/";
/** How long the harness waits for a save (R4.1). */
export const SAVE_WAIT_MS = 2000;

/** The tools that only read: a read causes no save (R4.1). Every other tool can write. */
const READ_ONLY_TOOLS: Record<string, true> = {
  read: true,
  grep: true,
  glob: true,
  find: true,
  ls: true,
  web_search: true,
  lsp: true,
  wait: true,
};

export function canWrite(toolName: string): boolean {
  return READ_ONLY_TOOLS[toolName] !== true;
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
}

export type SaveState = "local" | "stored" | "recorded" | "superseded";

export interface SaveAnswer {
  state: SaveState;
  /** Why a save is local: vwsd's error, or no answer in time. */
  error?: string;
  notCaptured: string[];
  scratchNotSaved: boolean;
  uncovered: string[];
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
  varint(save, 1); // reason TOOL_CALL
  bytesField(save, 2, textEncoder.encode(r.sessionId));
  bytesField(save, 3, textEncoder.encode(r.toolCallId));
  varint(save, (4 << 3) | 0);
  varint(save, r.waitMs);
  bytesField(save, 5, textEncoder.encode(r.workspacePath));
  const request: number[] = [];
  bytesField(request, 15, textEncoder.encode(r.sessionId));
  bytesField(request, 10, Uint8Array.from(save));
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
  const local = (error: string): SaveAnswer => ({
    state: "local",
    error,
    notCaptured: [],
    scratchNotSaved: false,
    uncovered: [],
  });
  const { promise, resolve } = Promise.withResolvers<SaveAnswer>();
  const conn = connect(socket);
  let buffer = Buffer.alloc(0);
  const timer = setTimeout(() => {
    conn.destroy();
    resolve(local(`no answer from vwsd within ${deadlineMs} ms`));
  }, deadlineMs);
  conn.on("connect", () => conn.write(encodeSaveRequest(r)));
  conn.on("data", (chunk) => {
    buffer = Buffer.concat([buffer, Buffer.from(chunk as Uint8Array)]);
    if (buffer.length < 4 || buffer.length < 4 + buffer.readUInt32BE(0)) return;
    clearTimeout(timer);
    conn.end();
    try {
      resolve(decodeSaveAnswer(buffer.subarray(4, 4 + buffer.readUInt32BE(0))));
    } catch (error) {
      resolve(local(`unreadable answer from vwsd: ${(error as Error).message}`));
    }
  });
  conn.on("error", (error) => {
    clearTimeout(timer);
    resolve(local(`vwsd: ${error.message}`));
  });
  conn.on("close", () => {
    clearTimeout(timer);
    resolve(local("vwsd closed the socket before it answered"));
  });
  return promise;
}
