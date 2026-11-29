import { expect, test } from "bun:test";
import { join } from "node:path";
import { chmod } from "node:fs/promises";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { askClaude } from "../models";
import { prepareOwnerRun } from "../owner-runtime";
import { askAgent } from "../fresh-agent";

const directory = temporaryDirectory("owner-eval-runtime-");
restoreEnvironment(["ANTHROPIC_BASE_URL", "MODEL_GATEWAY_KEY_FILE"]);

test("skill startup gets the case's config, dated principles and a writable local ledger", async () => {
  const modelsFile = join(directory, "models.yml");
  await Bun.write(modelsFile, "providers: {}\n");
  const runtime = await prepareOwnerRun({ out: join(directory, "run"), model: "claude-opus-5-5", omp: process.execPath, modelsFile });
  const prepared = await runtime.prepare("skill", "case-one", 0, "Judge this approval", ["2026-01-01T00:00:00Z: Use the cache."], []);
  expect(prepared).toBeDefined();
  const config = await Bun.file(join(prepared.home, ".config/legion/owner-proxy.yaml")).json();
  expect(config.kinds).toEqual({ approvals: "shadow", questions: "shadow", code_owner_reviews: "shadow", deployments: "shadow" });
  expect(await Bun.file(config.principles).text()).toBe("2026-01-01T00:00:00Z: Use the cache.");
  expect(config.ledger.startsWith(prepared.directory)).toBe(true);
  expect(prepared.tools).toBe("read,write,bash");
  expect(prepared.prompt.includes("Read the config")).toBe(true);
  expect(prepared.environment?.DISPATCH_TOKEN).toBeUndefined();
  expect(prepared.environment?.GH_TOKEN).toBeUndefined();
});

test("gateway key-file override reaches the same request path as the pod key", async () => {
  const keyFile = join(directory, "gateway-key");
  await Bun.write(keyFile, "fixture-not-a-secret\n");
  const server = Bun.serve({ port: 0, fetch(request) {
    const authorized = request.headers.get("x-api-key") === "fixture-not-a-secret";
    return Response.json(authorized ? { model: "test-model", content: [{ type: "text", text: "ACT" }], usage: { input_tokens: 1, output_tokens: 1 } } : { error: "wrong fixture credential" }, { status: authorized ? 200 : 401 });
  }});
  try {
    process.env.ANTHROPIC_BASE_URL = `http://127.0.0.1:${server.port}`;
    process.env.MODEL_GATEWAY_KEY_FILE = keyFile;
    const answer = await askClaude({ model: "test-model", prompt: { system: "Choose", user: "Test", labels: ["ACT", "LEAVE"] } });
    expect(answer.fault).toBeNull();
    expect(answer.chosen).toEqual(["ACT"]);
  } finally { await server.stop(true); }
});

test("the process disables no-guidance discovery and filters the guided arm to its staged skill", async () => {
  const executable = join(directory, "agent-boundary.js");
  await Bun.write(executable, `#!${process.execPath}\nconst args = process.argv.slice(2);\nconst filter = args.indexOf('--skills');\nconst text = args.includes('--no-skills') ? 'NO SKILLS' : filter >= 0 ? args[filter + 1] : 'CONTAMINATED';\nconsole.log(JSON.stringify({type:'message_end', message:{role:'assistant',model:'test-model',content:[{type:'text',text}]}}));\n`);
  await chmod(executable, 0o700);
  const runtime = await prepareOwnerRun({ out: join(directory, "isolation"), model: "test-model", omp: executable, modelsFile: join(directory, "models.yml") });
  const plain = await runtime.prepare("none", "plain", 0, "Judge", [], []);
  const guided = await runtime.prepare("skill", "guided", 0, "Judge", [], []);
  const results = await Promise.all([askAgent(executable, plain), askAgent(executable, guided)]);
  expect(results.map(result => result.text)).toEqual(["NO SKILLS", "owner-proxy"]);
});
