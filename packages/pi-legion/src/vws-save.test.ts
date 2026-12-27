import { afterEach, describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { createServer, type Server } from "node:net";
import { tmpdir } from "node:os";
import path from "node:path";
import {
  canWrite,
  decodeSaveAnswer,
  encodeSaveRequest,
  requestSave,
  saveLine,
  virtualWorkspace,
} from "./vws-save";

// Each vector is protobuf-go's encoding of the same message (lattice gen/lattice/vws/v1), so the
// hook's hand-written encoding is held to the generated one, not to itself.
const GO_REQUEST =
  "0a367a03732d31522f08011203732d311a0663616c6c2d3720d00f2a1b2f7677732f776f726b7370616365732f6f2f722f696e6672612d31";
const GO_RECORDED =
  "12295227080312030102031a010922192e6a6a2f776f726b696e675f636f70792f636865636b6f75742801";
const GO_SUPERSEDED = "120452020804";
const GO_ERROR = "1a120803120e6e6f207361766520736572766572";

const hex = (s: string) => Uint8Array.from(Buffer.from(s, "hex"));
const WORKSPACE = "/vws/workspaces/o/r/infra-1";

describe("the save request", () => {
  test("encodes as protobuf-go encodes K4's save member", () => {
    const frame = encodeSaveRequest({
      sessionId: "s-1",
      toolCallId: "call-7",
      waitMs: 2000,
      workspacePath: WORKSPACE,
    });
    const body = hex(GO_REQUEST);
    expect(new DataView(frame.buffer, frame.byteOffset).getUint32(0)).toBe(body.length);
    expect(Buffer.from(frame.subarray(4)).toString("hex")).toBe(GO_REQUEST);
  });
});

describe("the save answer", () => {
  test("reads a recorded save with what it did not capture", () => {
    expect(decodeSaveAnswer(hex(GO_RECORDED))).toEqual({
      state: "recorded",
      notCaptured: [".jj/working_copy/checkout"],
      scratchNotSaved: true,
      uncovered: [],
    });
  });
  test("reads a superseded save and an error", () => {
    expect(decodeSaveAnswer(hex(GO_SUPERSEDED)).state).toBe("superseded");
    expect(decodeSaveAnswer(hex(GO_ERROR))).toEqual({
      state: "local",
      error: "UNAVAILABLE: no save server",
      notCaptured: [],
      scratchNotSaved: false,
      uncovered: [],
    });
  });
});

describe("the tool result's line", () => {
  test("says what the save reached and names what is not off the pod", () => {
    expect(saveLine(decodeSaveAnswer(hex(GO_RECORDED)))).toBe(
      "save: recorded; not captured (changed while read): .jj/working_copy/checkout; the scratch directory was not saved"
    );
    expect(saveLine(decodeSaveAnswer(hex(GO_ERROR)))).toBe(
      "save: local (UNAVAILABLE: no save server)"
    );
  });
});

describe("the tool result's line, beyond capture", () => {
  test("names each path not covered in time, the scratch directory and a superseded pod", () => {
    const line = saveLine({
      state: "superseded",
      notCaptured: [],
      uncovered: ["big/one.bin", "big/two.bin"],
      scratchNotSaved: true,
    });
    expect(line).toMatch(/\bsuperseded\b/);
    expect(line).toContain("big/one.bin");
    expect(line).toContain("big/two.bin");
    expect(line).toContain("scratch");
  });
});

// The read-only lsp actions are omp's LSP_READONLY_ACTIONS (packages/coding-agent/src/lsp/servers.ts
// at oh-my-pi edd82844, the commit .omp-pin names), read from omp, not from vws-save.ts.
describe("which calls can write", () => {
  test("no read-only tool and no read-only lsp action asks for a save", () => {
    for (const tool of ["read", "grep", "glob", "find", "ls", "web_search", "wait"])
      expect([tool, canWrite(tool, {})]).toEqual([tool, false]);
    for (const action of [
      "diagnostics",
      "definition",
      "type_definition",
      "implementation",
      "references",
      "hover",
      "symbols",
      "status",
      "capabilities",
      "HOVER",
    ])
      expect([action, canWrite("lsp", { action })]).toEqual([action, false]);
  });
  test("every other lsp action and every other tool asks for a save", () => {
    for (const action of ["rename", "rename_file", "code_actions", "reload", "request", ""])
      expect([action, canWrite("lsp", { action })]).toEqual([action, true]);
    for (const tool of ["write", "edit", "bash", "eval", "ast_edit", "task"])
      expect([tool, canWrite(tool, {})]).toEqual([tool, true]);
  });
});

describe("which workspace saves", () => {
  test("only a virtual workspace saves", () => {
    expect(virtualWorkspace({ LEGION_WORKSPACE: WORKSPACE })).toBe(WORKSPACE);
    expect(
      virtualWorkspace({ LEGION_WORKSPACE: "/legion/workspaces/o/r/infra-1" })
    ).toBeUndefined();
    expect(virtualWorkspace({})).toBeUndefined();
  });
});

const servers: Server[] = [];
const dirs: string[] = [];
afterEach(() => {
  for (const s of servers.splice(0)) s.close();
  for (const d of dirs.splice(0)) rmSync(d, { recursive: true, force: true });
});

/** A record.sock that reads one framed request and answers with reply, or never answers. */
async function recordSocket(
  reply: string | undefined
): Promise<{ socket: string; got: Promise<Buffer> }> {
  const dir = mkdtempSync(path.join(tmpdir(), "vws-save-"));
  dirs.push(dir);
  const socket = path.join(dir, "record.sock");
  const { promise: got, resolve } = Promise.withResolvers<Buffer>();
  const server = createServer((conn) => {
    let buf = Buffer.alloc(0);
    conn.on("data", (chunk) => {
      buf = Buffer.concat([buf, Buffer.from(chunk as Uint8Array)]);
      if (buf.length >= 4 && buf.length >= 4 + buf.readUInt32BE(0)) {
        resolve(buf);
        if (reply === undefined) return;
        const body = Buffer.from(reply, "hex");
        const head = Buffer.alloc(4);
        head.writeUInt32BE(body.length);
        conn.end(Buffer.concat([head, body]));
      }
    });
  });
  servers.push(server);
  const listening = Promise.withResolvers<void>();
  server.listen(socket, listening.resolve);
  await listening.promise;
  return { socket, got };
}

describe("a save on record.sock", () => {
  test("sends the request and reads vwsd's answer", async () => {
    const { socket, got } = await recordSocket(GO_RECORDED);
    const answer = await requestSave(
      socket,
      { sessionId: "s-1", toolCallId: "call-7", waitMs: 2000, workspacePath: WORKSPACE },
      2500
    );
    expect(answer.state).toBe("recorded");
    expect((await got).subarray(4).toString("hex")).toBe(GO_REQUEST);
  });
  test("is local when vwsd does not answer in time, naming why", async () => {
    const { socket } = await recordSocket(undefined);
    const started = Date.now();
    const answer = await requestSave(
      socket,
      { sessionId: "s-1", toolCallId: "call-7", waitMs: 50, workspacePath: WORKSPACE },
      200
    );
    expect(answer.state).toBe("local");
    expect(answer.error).toContain("no answer");
    expect(Date.now() - started).toBeLessThan(2000);
  });
  test("is local when no vwsd listens", async () => {
    const answer = await requestSave(
      "/nonexistent/record.sock",
      { sessionId: "s", toolCallId: "c", waitMs: 50, workspacePath: WORKSPACE },
      200
    );
    expect(answer.state).toBe("local");
  });
});
