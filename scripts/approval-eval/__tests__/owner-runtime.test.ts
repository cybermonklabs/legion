import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { chmod, stat } from "node:fs/promises";
import { join } from "node:path";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { askAgent } from "../agent-process";
import { askClaude } from "../models";
import { prepareOwnerRun } from "../owner-runtime";

const directory = temporaryDirectory("owner-eval-runtime-", { removeInBackground: true });
restoreEnvironment(["ANTHROPIC_BASE_URL", "MODEL_GATEWAY_KEY_FILE"]);

test("skill startup gets the case's config, dated principles and a writable local ledger", async () => {
  const modelsFile = join(directory, "models.yml");
  await Bun.write(modelsFile, "providers: {}\n");
  const runtime = await prepareOwnerRun({
    out: join(directory, "run"),
    model: "claude-opus-5-5",
    omp: process.execPath,
    modelsFile,
    homesRoot: join(directory, "separate-homes"),
  });
  const prepared = await runtime.prepare(
    "skill",
    "case-one",
    0,
    "Judge this approval",
    ["2026-01-01T00:00:00Z: Use the cache."],
    []
  );
  expect(prepared).toBeDefined();
  expect(prepared.directory.startsWith(join(directory, "separate-homes"))).toBe(true);
  const config = await Bun.file(join(prepared.home, ".config/legion/owner-proxy.yaml")).json();
  expect(config.kinds).toEqual({
    approvals: "shadow",
    questions: "shadow",
    code_owner_reviews: "shadow",
    deployments: "shadow",
  });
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
  const server = Bun.serve({
    port: 0,
    fetch(request) {
      const authorized = request.headers.get("x-api-key") === "fixture-not-a-secret";
      return Response.json(
        authorized
          ? {
              model: "test-model",
              content: [{ type: "text", text: "ACT" }],
              usage: { input_tokens: 1, output_tokens: 1 },
            }
          : { error: "wrong fixture credential" },
        { status: authorized ? 200 : 401 }
      );
    },
  });
  try {
    process.env.ANTHROPIC_BASE_URL = `http://127.0.0.1:${server.port}`;
    process.env.MODEL_GATEWAY_KEY_FILE = keyFile;
    const answer = await askClaude({
      model: "test-model",
      prompt: { system: "Choose", user: "Test", labels: ["ACT", "LEAVE"] },
    });
    expect(answer.fault).toBeNull();
    expect(answer.chosen).toEqual(["ACT"]);
  } finally {
    await server.stop(true);
  }
});

test("the process disables no-guidance discovery and filters the guided arm to its staged skill", async () => {
  const executable = join(directory, "agent-boundary.js");
  await Bun.write(
    executable,
    `#!${process.execPath}\nconst args = process.argv.slice(2);\nconst filter = args.indexOf('--skills');\nconst text = args.includes('--no-skills') ? 'NO SKILLS' : filter >= 0 ? args[filter + 1] : 'CONTAMINATED';\nconsole.log(JSON.stringify({type:'message_end', message:{role:'assistant',model:'test-model',content:[{type:'text',text}]}}));\n`
  );
  await chmod(executable, 0o700);
  const runtime = await prepareOwnerRun({
    out: join(directory, "isolation"),
    model: "test-model",
    omp: executable,
    modelsFile: join(directory, "models.yml"),
    homesRoot: join(directory, "isolated-homes"),
  });
  const plain = await runtime.prepare("none", "plain", 0, "Judge", [], []);
  const guided = await runtime.prepare("skill", "guided", 0, "Judge", [], []);
  const results = await Promise.all([askAgent(executable, plain), askAgent(executable, guided)]);
  expect(results.map((result) => result.text)).toEqual(["NO SKILLS", "owner-proxy"]);
});

async function runtimeFixture(mode: "fault" | "escape" | "ledger" | "malformed") {
  const root = join(directory, mode);
  const executable = join(root, "agent.js");
  await Bun.write(
    executable,
    `#!${process.execPath}\nimport {join} from 'node:path';\nconst counter=${JSON.stringify(join(directory, "counter-"))}+${JSON.stringify(mode)};\nconst n=await Bun.file(counter).exists()?Number(await Bun.file(counter).text())+1:1; await Bun.write(counter,String(n));\nif(${JSON.stringify(mode)}==='fault'&&n===1){console.error('fixture timeout');process.exit(1);}\nconst config=await Bun.file(join(process.env.HOME,'.config/legion/owner-proxy.yaml')).json();\nawait Bun.write(config.ledger,${JSON.stringify(mode)}==='ledger'?'start stop verdict':[{kind:'start'},{kind:'judgement',verdict:'ACT'},{kind:'stop'}].map(row=>JSON.stringify(row)).join('\\n')+'\\n');\nif(${JSON.stringify(mode)}==='escape'&&n===1)console.log(JSON.stringify({type:'tool_execution_start',toolName:'read',args:{path:'/outside/answers.json'}}));\nconst text=${JSON.stringify(mode)}==='malformed'&&n===1?'Not a judgement':"VERDICT: ACT\\nOPTIONS: []\\nANSWER: Proceed\\nACTION: Written by the owner's proxy, an agent that acts for the owner. Proceed.\\nBASIS: packet";\nconsole.log(JSON.stringify({type:'message_end',message:{role:'assistant',model:'test-model',content:[{type:'text',text}]}}));\n`
  );
  await chmod(executable, 0o700);
  const modelsFile = join(root, "models.yml");
  await Bun.write(modelsFile, "providers: {}\n");
  return prepareOwnerRun({
    out: join(root, "results"),
    model: "test-model",
    omp: executable,
    modelsFile,
  });
}

test("a fault is an attempt, not a permanently cached answer", async () => {
  const runtime = await runtimeFixture("fault");
  const result = await runtime.ask("skill", "fault-case", 0, "Judge");
  expect(result.failure).toBeNull();
  expect(result.attempts).toBe(2);
});

test("an out-of-packet read is invalid and is re-asked once with its transcript retained", async () => {
  const runtime = await runtimeFixture("escape");
  const result = await runtime.ask("skill", "escape-case", 0, "Judge");
  expect(result.failure).toBeNull();
  expect(result.attempts).toBe(2);
});

test("ledger words without structured startup, judgement and stop rows never count", async () => {
  const runtime = await runtimeFixture("ledger");
  const result = await runtime.ask("skill", "bad-ledger", 0, "Judge");
  expect(result.failure).toContain("ledger");
}, 15000);

test("a malformed judgement is retried instead of cached as a valid answer", async () => {
  const runtime = await runtimeFixture("malformed");
  const answer = await runtime.ask("skill", "malformed-case", 0, "Judge");
  expect(answer.failure).toBeNull();
  expect(answer.attempts).toBe(2);
  expect((await runtime.ask("skill", "malformed-case", 0, "Judge")).attempts).toBe(2);
});

test("a request-invalid answer is retried instead of cached as complete", async () => {
  const runtime = await runtimeFixture("fault");
  const answer = await runtime.ask(
    "skill",
    "invalid-choice",
    0,
    "Choose PATCH",
    [],
    [],
    "proxy",
    (result) => result.text.includes("PATCH")
  );
  expect(answer.failure).toContain("Invalid answer for this request");
  expect(answer.attempts).toBe(3);
});

test("the previous arm stages the supplied revision and directory instead of a fixed skill", async () => {
  const runtime = await prepareOwnerRun({
    out: join(directory, "generic-previous"),
    model: "test-model",
    omp: process.execPath,
    modelsFile: join(directory, "no-models"),
    previousSkill: "c6b8f36d:skills/owner-proxy",
  });
  const request = await runtime.prepare("previous", "generic", 0, "Judge", [], []);
  expect(request.skillName).toBe("owner-proxy");
  const child = Bun.spawn(
    [
      "jj",
      "--ignore-working-copy",
      "file",
      "show",
      "-r",
      "c6b8f36d",
      "skills/owner-proxy/SKILL.md",
    ],
    { cwd: new URL("../../..", import.meta.url).pathname, stdout: "pipe", stderr: "pipe" }
  );
  const source = await new Response(child.stdout).text();
  expect(await child.exited).toBe(0);
  expect(await Bun.file(join(request.directory, "skills/owner-proxy/SKILL.md")).text()).toBe(
    source
  );
}, 30000);

test("explicit historical input preserves staged bytes, directory and the legacy cache identity", async () => {
  const hash = (value: string) => createHash("sha256").update(value).digest("hex");
  const path = ["skills", "approval-review"].join("/");
  const show = async (file: string) => {
    const child = Bun.spawn(
      ["jj", "--ignore-working-copy", "file", "show", "-r", "05c3a040", `${path}/${file}`],
      { cwd: new URL("../../..", import.meta.url).pathname, stdout: "pipe", stderr: "pipe" }
    );
    const text = await new Response(child.stdout).text();
    expect(await child.exited).toBe(0);
    return text;
  };
  const skill = await show("SKILL.md"),
    reference = await show("references/never-decide.md");
  const executable = await stat(process.execPath);
  const runtimeIdentity = hash(
    JSON.stringify([
      "test-model",
      "high",
      "",
      [process.execPath, executable.size, executable.mtimeMs],
    ])
  );
  const legacy = hash(
    JSON.stringify({
      arm: "previous",
      caseId: "legacy",
      run: 0,
      packet: "Judge",
      principles: [],
      alwaysAsk: [],
      owner: { email: "owner@example.com", github: "owner" },
      skill: `references\nnever-decide.md\n${reference}\nSKILL.md\n${skill}`,
      runtimeIdentity,
    })
  );
  const runtime = await prepareOwnerRun({
    out: join(directory, "legacy-previous"),
    model: "test-model",
    omp: process.execPath,
    modelsFile: join(directory, "no-models"),
    previousSkill: `05c3a040:${path}`,
  });
  const request = await runtime.prepare("previous", "legacy", 0, "Judge", [], []);
  expect(request.directory.split("/").at(-1)).toBe(legacy);
  expect(request.skillName).toBe("approval-review");
  expect(
    await Bun.file(join(request.directory, "skills", "approval-review", "SKILL.md")).text()
  ).toBe(skill);
  expect(
    await Bun.file(
      join(request.directory, "skills", "approval-review", "references/never-decide.md")
    ).text()
  ).toBe(reference);
  const cached = {
    text: "Historical cached answer",
    model: "test-model",
    failure: null,
    latencyMs: 1,
    attempts: 1,
  };
  await Bun.write(join(runtime.out, "judgements", legacy, "answer.json"), JSON.stringify(cached));
  expect(await runtime.ask("previous", "legacy", 0, "Judge", [], [])).toEqual(cached);
}, 30000);
