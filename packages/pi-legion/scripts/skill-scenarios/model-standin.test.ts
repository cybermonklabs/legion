import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { STANDIN_SCRIPT } from "./model-standin";
import { REQUEST_TIMEOUT_MS } from "./production-dispatch";

// Every row runs model-standin.ts as rig.sh does, a process of its own, and posts Messages requests
// to it as Oh My Pi's Anthropic provider does.
const work = temporaryDirectory("model-standin");
let runs = 0;

/** One block of a streamed reply: a text, or a tool_use with its id, its tool and its input. */
type Answered =
  | { type: "text"; text: string }
  | { type: "tool_use"; id: string; name: string; input: Record<string, unknown> };

/** The blocks of one Anthropic Messages event stream, each put together from its deltas. */
function blocksOf(stream: string): Answered[] {
  const blocks: { type: string; id?: string; name?: string; text: string; json: string }[] = [];
  for (const data of stream.split("\n").filter((line) => line.startsWith("data: "))) {
    const event = JSON.parse(data.slice("data: ".length));
    if (event.type === "content_block_start")
      blocks[event.index] = { ...event.content_block, text: "", json: "" };
    if (event.type === "content_block_delta") {
      const block = blocks[event.index];
      if (block === undefined) continue;
      if (event.delta.type === "text_delta") block.text += event.delta.text;
      if (event.delta.type === "input_json_delta") block.json += event.delta.partial_json;
    }
  }
  return blocks.map((block) =>
    block.type === "tool_use"
      ? {
          type: "tool_use",
          id: block.id ?? "",
          name: block.name ?? "",
          input: JSON.parse(block.json),
        }
      : { type: "text", text: block.text }
  );
}

/** A stand-in serving MODE (SKILL_SCENARIOS_MODEL) with SCRIPT beside its log, and a way to post one
 * Messages turn to it. */
async function standin(mode: string, script?: object) {
  const dir = path.join(work, `run-${++runs}`);
  mkdirSync(dir, { recursive: true });
  const log = path.join(dir, "model-standin.jsonl");
  const writeScript = (script: object) =>
    writeFileSync(path.join(dir, STANDIN_SCRIPT), JSON.stringify(script));
  if (script !== undefined) writeScript(script);
  const server = Bun.spawn(
    [process.execPath, path.join(import.meta.dir, "model-standin.ts"), log],
    {
      env: { PATH: process.env.PATH ?? "", SKILL_SCENARIOS_MODEL: mode },
      stdout: "pipe",
      stderr: "pipe",
      timeout: REQUEST_TIMEOUT_MS,
    }
  );
  const reader = server.stdout.getReader();
  let printed = "";
  while (!printed.includes("\n")) {
    const { value, done } = await reader.read();
    if (done) break;
    printed += new TextDecoder().decode(value);
  }
  const base = /^listening on (\S+)/.exec(printed)?.[1] ?? "";
  const turn = async (messages: object[]) => {
    const response = await fetch(`${base}/anthropic/v1/messages`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ model: "standin-model", stream: true, messages }),
      signal: AbortSignal.timeout(REQUEST_TIMEOUT_MS),
    });
    return { status: response.status, blocks: blocksOf(await response.text()) };
  };
  return { server, turn, writeScript };
}

const report = {
  op: "report_defect",
  issue: "ACME-1",
  defect: "path check: src/config.ts loadConfig returns DEFAULTS on a parse error",
  head: "a".repeat(40),
};
const completion = {
  op: "handoff_complete",
  summary: "path check",
  plan_rating: 3,
  plan_reason: "path check",
};
const script = {
  calls: [
    { tool: "legion", input: report },
    { tool: "legion", input: completion },
  ],
};
const task = { role: "user", content: [{ type: "text", text: "Your retro of ACME-1." }] };

test("standin-report answers a turn whose script arrives after Bun's default idle timeout", async () => {
  const { server, turn, writeScript } = await standin("standin-report");
  try {
    // Bun's HTTP server times out on real socket inactivity, not the test's JavaScript clock.
    const [first] = await Promise.all([
      turn([task]),
      Bun.sleep(11_000).then(() => writeScript(script)),
    ]);
    expect(first.status).toBe(200);
    expect(first.blocks).toMatchObject([{ type: "tool_use", name: "legion", input: report }]);
  } finally {
    server.kill();
    await server.exited;
  }
}, 30_000);
