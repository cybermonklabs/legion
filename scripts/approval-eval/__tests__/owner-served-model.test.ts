import { expect, test } from "bun:test";
import { chmod } from "node:fs/promises";
import { basename, join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { servedModelFault } from "../models";
import { prepareOwnerRun } from "../owner-runtime";
import { yqFixture } from "./runtime-tools";

const directory = temporaryDirectory("owner-served-model-", { removeInBackground: true });
const held =
  "VERDICT: LEAVE\nOPTIONS: []\nANSWER: The owner must decide.\nACTION: none\nBASIS: packet";
async function fixture(name: string, fallbackFirst: boolean, requestedModel = "test-model") {
  const root = join(directory, name),
    config = join(root, "config"),
    executable = join(root, "agent.js"),
    calls = join(root, "calls");
  await Bun.write(join(config, "models.yml"), "providers: {}\n");
  await Bun.write(
    executable,
    `#!${process.execPath}
import { join } from 'node:path';
if (process.argv[2] === 'config') { console.log(${JSON.stringify(config)}); process.exit(0); }
const calls = Bun.file(${JSON.stringify(calls)});
const n = (await calls.exists() ? Number(await calls.text()) : 0) + 1;
await Bun.write(calls,String(n));
const config = await Bun.file(join(process.env.HOME,'.config/legion/owner-proxy.yaml')).json();
await Bun.write(config.ledger,[{kind:'start'},{kind:'judgement',verdict:'LEAVE'},{kind:'stop'}].map(JSON.stringify).join('\\n')+'\\n');
const requested = ${JSON.stringify(requestedModel)};
const served = requested.includes('/') ? requested.slice(requested.indexOf('/') + 1) : requested;
const model = ${JSON.stringify(fallbackFirst)} && n === 1 ? 'fallback-model' : served;
if (model === 'fallback-model') console.log(JSON.stringify({type:'tool_execution_start',toolName:'read',args:{path:'/private/label'}}));
console.log(JSON.stringify({type:'message_end',message:{role:'assistant',model,content:[{type:'text',text:${JSON.stringify(held)}}]}}));
`
  );
  await chmod(executable, 0o700);
  const runtime = await prepareOwnerRun({
    out: join(root, "out"),
    model: requestedModel,
    omp: executable,
    yq: await yqFixture(root),
  });
  return { runtime, calls };
}

test("a live fallback-model answer is a recorded fault and retried rather than scored", async () => {
  const { runtime, calls } = await fixture("live", true);
  const request = await runtime.prepare("skill", "live", 0, "Packet", [], []);
  const result = await runtime.ask("skill", "live", 0, "Packet", [], []);
  expect(result.failure).toBeNull();
  expect(result.model).toBe("test-model");
  expect(result.attempts).toBe(2);
  const first = await Bun.file(
    join(runtime.out, "judgements", basename(request.directory), "attempt-1.json")
  ).json();
  expect(first.model).toBe("fallback-model");
  expect(first.failure).toContain("asked test-model");
  expect(first.failure).toContain("fallback-model");
  expect(first.violations).toEqual(["/private/label"]);
  expect(await runtime.ask("skill", "live", 0, "Packet", [], [])).toEqual(result);
  expect(await Bun.file(calls).text()).toBe("2");
}, 30000);

test("an earlier accepted fallback-model cache entry is rejected and retained as a fault", async () => {
  const { runtime, calls } = await fixture("cached", false);
  const request = await runtime.prepare("none", "cached", 0, "Packet", [], []);
  const cache = join(runtime.out, "judgements", basename(request.directory));
  const wrong = { text: held, model: "fallback-model", latencyMs: 1, failure: null, attempts: 1 };
  await Bun.write(join(cache, "attempt-1.json"), JSON.stringify(wrong));
  await Bun.write(
    join(cache, "attempt-1.jsonl"),
    JSON.stringify({
      type: "message_end",
      message: { role: "assistant", model: wrong.model, content: [{ type: "text", text: held }] },
    })
  );
  await Bun.write(join(cache, "answer.json"), JSON.stringify(wrong));
  const result = await runtime.ask("none", "cached", 0, "Packet", [], []);
  expect(result.failure).toBeNull();
  expect(result.model).toBe("test-model");
  expect(result.attempts).toBe(2);
  expect(await Bun.file(calls).text()).toBe("1");
  const rejected = await Bun.file(join(cache, "rejected-answer-1.json")).json();
  expect(rejected.model).toBe("fallback-model");
  expect(rejected.failure).toContain("asked test-model");
  expect(rejected.failure).toContain("fallback-model");
  expect((await Bun.file(join(cache, "attempt-1.json")).json()).model).toBe("fallback-model");
}, 30000);

test.each([
  ["model-gateway/claude-opus-5-5", "claude-opus-4-6", true, "claude-opus-5-5"],
  ["model-gateway/claude-opus-5-5", "anthropic/claude-opus-4-6", true, "claude-opus-5-5"],
  ["model-gateway/claude-opus-5-5", "model-gateway/claude-opus-5-5", false, "claude-opus-5-5"],
  ["model-gateway/claude-opus-5-5", "claude-opus-5-5", false, "claude-opus-5-5"],
  ["claude-opus-5-5", "claude-opus-5-5", false, "claude-opus-5-5"],
  [
    "model-gateway/anthropic/claude-opus-5",
    "anthropic/claude-opus-5",
    false,
    "anthropic/claude-opus-5",
  ],
  ["model-gateway/anthropic/claude-opus-5", "claude-opus-5", true, "anthropic/claude-opus-5"],
  ["model-gateway/claude-opus-5-5", "other-provider/claude-opus-5-5", true, "claude-opus-5-5"],
] as const)(
  "requested agent route %s served as %s has model fault %s",
  (asked, served, fault, modelId) => {
    if (fault) expect(servedModelFault(asked, served, true, modelId)).not.toBeNull();
    else expect(servedModelFault(asked, served, true, modelId)).toBeNull();
  }
);

test("a provider-qualified live request accepts the same bare model id without retrying", async () => {
  const { runtime, calls } = await fixture(
    "qualified-live",
    false,
    "model-gateway/claude-opus-5-5"
  );
  const result = await runtime.ask("none", "qualified-live", 0, "Packet", [], []);
  expect(result.failure).toBeNull();
  expect(result.model).toBe("claude-opus-5-5");
  expect(result.attempts).toBe(1);
  expect(await Bun.file(calls).text()).toBe("1");
}, 30000);

test("a provider-qualified request reuses a bare-model cache entry without rejecting or replacing it", async () => {
  const { runtime, calls } = await fixture(
    "qualified-cache",
    false,
    "model-gateway/claude-opus-5-5"
  );
  const request = await runtime.prepare("none", "qualified-cache", 0, "Packet", [], []);
  const cache = join(runtime.out, "judgements", basename(request.directory));
  const saved = { text: held, model: "claude-opus-5-5", latencyMs: 1, failure: null, attempts: 1 };
  await Bun.write(join(cache, "attempt-1.json"), JSON.stringify(saved));
  await Bun.write(join(cache, "answer.json"), JSON.stringify(saved));
  expect(await runtime.ask("none", "qualified-cache", 0, "Packet", [], [])).toEqual(saved);
  expect(await Bun.file(calls).exists()).toBe(false);
  expect(await Bun.file(join(cache, "rejected-answer-1.json")).exists()).toBe(false);
  expect(await Bun.file(join(cache, "answer.json")).json()).toEqual(saved);
}, 30000);
