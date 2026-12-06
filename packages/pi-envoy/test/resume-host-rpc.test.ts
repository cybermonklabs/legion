import { afterEach, expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import { type Cleanup, spawnRpc } from "@legion/pi-shared/test/omp-harness";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { RESUME_PROOF_ROOT } from "./resume-host-contract";

const directories = temporaryDirectories("resume-rpc-framing", { root: RESUME_PROOF_ROOT });
const cleanup: Cleanup = [];
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close();
});

test("RPC consumers receive split and adjacent frames in order and reject an unsuccessful reply", async () => {
  const root = directories("frames");
  const binary = path.join(root, "rpc-peer");
  const text = "split-雪-".repeat(65_536);
  // This peer exercises the transport only. Compiled-host proofs still run the supplied host.
  await writeFile(
    binary,
    `#!${process.execPath}
import { writeSync } from "node:fs";
import { createInterface } from "node:readline";
for await (const line of createInterface({ input: process.stdin })) {
  const command = JSON.parse(line);
  if (command.type === "split") {
    const frame = Buffer.from(JSON.stringify({ type: "response", id: command.id, success: true, data: { text: "split-雪-".repeat(65_536) } }) + "\\n");
    for (let at = 0; at < frame.length; at += 4093) {
      const end = Math.min(at + 4093, frame.length);
      let written = at;
      while (written < end) written += writeSync(1, frame.subarray(written, end));
    }
  } else {
    const frames = [
      { type: "notice", order: 1 },
      { type: "response", id: command.id, success: false, error: "intentional refusal" },
      { type: "notice", order: 2 },
    ];
    process.stdout.write(frames.map((frame) => JSON.stringify(frame)).join("\\n") + "\\n");
  }
}
`,
    { mode: 0o755 }
  );
  const frames: object[] = [];
  const delivered = Promise.withResolvers<void>();
  const rpc = spawnRpc(
    binary,
    {
      extensions: [],
      home: root,
      workspace: root,
      sessions: root,
      env: {},
      onFrame: (frame) => {
        frames.push(frame);
        if ("type" in frame && frame.type === "notice" && "order" in frame && frame.order === 2)
          delivered.resolve();
      },
    },
    cleanup
  );
  const reply = await rpc.command({ type: "split" });
  expect(reply.data).toEqual({ text });
  const refused = {
    type: "response",
    id: "harness-2",
    success: false,
    error: "intentional refusal",
  };
  await expect(rpc.command({ type: "refuse" })).rejects.toThrow(
    `omp refused RPC command: ${JSON.stringify(refused)}`
  );
  await settled(
    "the adjacent RPC frames to reach their consumer",
    Promise.race([delivered.promise, rpc.closed])
  );
  expect(frames).toEqual([
    reply,
    { type: "notice", order: 1 },
    refused,
    { type: "notice", order: 2 },
  ]);
  await rpc.end();
});
