import assert from "node:assert/strict";
import { appendFileSync, mkdirSync, mkdtempSync, realpathSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { dirname, join, resolve } from "node:path";
import { createInterface } from "node:readline";
import { Readable } from "node:stream";

const [depsArg, outputArg] = process.argv.slice(2);
assert(process.env.PROOF_JOB_NAME && depsArg && outputArg, "Run the probe on the build service with a dependency and an evidence directory");
const deps = resolve(depsArg);
const output = resolve(outputArg);
mkdirSync(output, { recursive: true });
const root = mkdtempSync("/work/tmp/cxcat.");
const cwd = join(root, "work");
mkdirSync(cwd);
const binary = realpathSync(join(deps, "node_modules/@openai/codex-linux-x64/vendor/x86_64-unknown-linux-musl/bin/codex"));
const { Terminal: Screen } = createRequire(join(deps, "package.json"))("@xterm/headless");
const model = "gpt-6.2-sol";
const ask = "request_user_input";
const askAsync = "request_user_input_async";
const messageAsync = "send_message_to_user_async";
const messageOff = ["-c", "features.send_message_to_user_async=false"];
const questionSetting = (enabled: boolean) => ["-c", `tools.experimental_request_user_input.enabled=${enabled}`];
const catalogSetting = (path: string) => ["-c", `model_catalog_json=${JSON.stringify(path)}`];
const dims = { cols: 140, rows: 42 };

function evidence(name: string, value: unknown) {
  const path = join(output, name);
  writeFileSync(path, `${JSON.stringify(value, null, 2)}\n`, { mode: 0o600 });
  return path;
}

async function until<T>(label: string, probe: () => T | undefined): Promise<T> {
  const deadline = performance.now() + 25_000;
  for (;;) {
    const value = probe();
    if (value !== undefined) return value;
    if (performance.now() >= deadline) throw new Error(`Timed out waiting for ${label}`);
    await Bun.sleep(60);
  }
}

type Env = Record<string, string>;

function setupHome(label: string, modelUrl: string): Env {
  const home = join(root, label);
  const codexHome = join(home, "c");
  mkdirSync(join(codexHome, "app-server-daemon"), { recursive: true });
  writeFileSync(join(codexHome, "app-server-daemon/settings.json"), '{"updater":{"autoUpdateEnabled":false}}\n');
  writeFileSync(join(codexHome, "config.toml"), [
    `model = ${JSON.stringify(model)}`, 'model_provider = "standin"', 'approval_policy = "never"',
    'sandbox_mode = "danger-full-access"', 'check_for_update_on_startup = false',
    '[analytics]', 'enabled = false',
    '[model_providers.standin]', 'name = "standin"', `base_url = ${JSON.stringify(modelUrl)}`,
    'wire_api = "responses"', 'experimental_bearer_token = "synthetic-local-only"',
    'requires_openai_auth = false', `[projects.${JSON.stringify(cwd)}]`, 'trust_level = "trusted"', '',
  ].join("\n"), { mode: 0o600 });
  return {
    PATH: `${dirname(process.execPath)}:${dirname(binary)}:/usr/bin:/bin`,
    HOME: home,
    CODEX_HOME: codexHome,
    TERM: "xterm-256color",
    LANG: "C.UTF-8",
    SHELL: "/bin/bash",
  };
}

type CatalogModel = { slug: string; experimental_supported_tools?: string[] } & Record<string, unknown>;
type Catalog = { models: CatalogModel[] } & Record<string, unknown>;

function command(env: Env, label: string, ...argv: string[]) {
  const child = Bun.spawnSync([binary, ...argv], { cwd, env, timeout: 25_000 });
  const stdout = child.stdout.toString();
  const stderr = child.stderr.toString();
  writeFileSync(join(output, `${label}.stderr`), stderr);
  assert.equal(child.exitCode, 0, `${binary} ${argv.join(" ")}\n${stderr}\n${stdout}`);
  return stdout.trim();
}

function readCatalog(env: Env, label: string, ...argv: string[]): Catalog {
  const catalog = JSON.parse(command(env, label, "debug", "models", ...argv)) as Catalog;
  assert(Array.isArray(catalog.models) && catalog.models.length > 0, `${label}: empty catalog`);
  assert(catalog.models.every(({ slug }) => typeof slug === "string" && slug.length > 0), `${label}: invalid slug`);
  assert.equal(new Set(catalog.models.map(({ slug }) => slug)).size, catalog.models.length, `${label}: duplicate slugs`);
  evidence(`${label}.json`, catalog);
  return catalog;
}

async function modelList(env: Env, label: string, args: string[]) {
  const child = Bun.spawn([binary, ...args, "app-server", "--stdio"], {
    cwd, env, stdin: "pipe", stdout: "pipe", stderr: Bun.file(join(output, `${label}.rpc.stderr`)),
  });
  const lines = createInterface({ input: Readable.fromWeb(child.stdout) });
  const responses = new Map<number, { id: number; result?: unknown; error?: unknown }>();
  let parseError: unknown;
  lines.on("line", (line) => {
    appendFileSync(join(output, `${label}.rpc.jsonl`), `${line}\n`);
    try {
      const response = JSON.parse(line);
      if (typeof response.id === "number") responses.set(response.id, response);
    } catch (error) {
      parseError = error;
    }
  });
  async function send(packet: object) {
    child.stdin.write(`${JSON.stringify(packet)}\n`);
    await child.stdin.flush();
  }
  async function request(id: number, method: string, params: object) {
    await send({ id, method, params });
    const reply = await until(`${label} ${method}`, () => {
      if (parseError) throw parseError;
      assert.equal(child.exitCode, null, `${label} app-server exited; see ${label}.rpc.stderr`);
      return responses.get(id);
    });
    assert(!reply.error, `${label} ${method}: ${JSON.stringify(reply.error)}`);
    return reply.result;
  }
  try {
    await request(1, "initialize", { clientInfo: { name: "catalog_probe", version: "1" } });
    await send({ method: "initialized", params: {} });
    const result = await request(2, "model/list", { includeHidden: false }) as {
      data: { model: string }[];
      nextCursor: string | null;
    };
    assert.equal(result.nextCursor, null, `${label}: model/list was paginated`);
    assert(result.data.length > 0, `${label}: model/list returned no rows`);
    return result.data.map((entry) => entry.model);
  } finally {
    child.stdin.end();
    if (child.exitCode === null) child.kill();
    await child.exited;
    lines.close();
  }
}

type OfferedTool = { type: string; name?: string; tools?: OfferedTool[] };
type ResponseInput = { type: string; role?: string; content?: unknown; tools?: OfferedTool[] };
type ModelRequest = { number: number; route?: string; model: string; title: boolean; session: string | null; offered: string[] };
const requests: ModelRequest[] = [];
const fixture = Bun.serve({ hostname: "127.0.0.1", port: 0, async fetch(request) {
  if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/responses") {
    return new Response("Fixture accepts only Responses POST", { status: 404 });
  }
  const body = await request.json();
  const title = body.text?.format?.type === "json_schema";
  const input: ResponseInput[] = body.input ?? [];
  const latest = JSON.stringify(input.findLast((entry) => entry.role === "user")?.content) ?? "";
  const route = title ? undefined : /\bCatalog probe ([a-z-]+)\b/.exec(latest)?.[1];
  const topLevelTools: OfferedTool[] = body.tools ?? [];
  const additionalTools = input.filter((entry) => entry.type === "additional_tools");
  const tools = [...topLevelTools, ...additionalTools.flatMap((entry) => entry.tools ?? [])];
  const offered = tools.flatMap((tool) => tool.tools
    ? tool.tools.map((entry) => `${tool.name}/${entry.name ?? entry.type}`)
    : [tool.name ?? tool.type]);
  const number = requests.length + 1;
  const record = { number, route, model: body.model, title, session: request.headers.get("session_id"), offered };
  requests.push(record);
  appendFileSync(join(output, "model-requests.jsonl"), `${JSON.stringify({ ...record, topLevelTools, additionalTools })}\n`);
  const id = `resp_${number}`;
  const item = {
    type: "message", role: "assistant", id: `msg_${number}`, status: "completed", phase: "final_answer",
    content: [{ type: "output_text", annotations: [], text: title ? '{"title":"Catalog probe"}' : `Finished catalog probe ${route}.` }],
  };
  const events = [
    { type: "response.created", response: { id } },
    { type: "response.output_item.done", item },
    { type: "response.completed", response: { id, usage: {
      input_tokens: 1, input_tokens_details: { cached_tokens: 0 }, output_tokens: 1,
      output_tokens_details: { reasoning_tokens: 0 }, total_tokens: 2,
    } } },
  ];
  return new Response(events.map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`).join(""), {
    headers: { "content-type": "text/event-stream" },
  });
} });

async function firstRequest(env: Env, label: string, args: string[]) {
  const screen = new Screen({ ...dims, allowProposedApi: true });
  let activity = "";
  screen.parser.registerOscHandler(7501, (data: string) => {
    const state = /^state=([^:]+):app=codex$/.exec(data)?.[1];
    if (state) activity = state;
    return false;
  });
  const decoder = new TextDecoder();
  const terminalLog = join(output, `${label}.terminal.log`);
  const tty = new Bun.Terminal({ ...dims, data(_terminal, bytes) {
    const chunk = decoder.decode(bytes, { stream: true });
    appendFileSync(terminalLog, chunk);
    screen.write(chunk);
  } });
  screen.onData((data: string) => tty.write(data));
  const argv = ["--no-alt-screen", ...args];
  const child = Bun.spawn([binary, ...argv], { cwd, env, detached: true, terminal: tty });
  const visible = () => {
    const buffer = screen.buffer.active;
    return Array.from({ length: dims.rows }, (_, row) => buffer.getLine(buffer.baseY + row)?.translateToString(true) ?? "").join("\n");
  };
  const composer = () => {
    const buffer = screen.buffer.active;
    return buffer.getLine(buffer.baseY + buffer.cursorY)?.translateToString(true) ?? "";
  };
  const offset = requests.length;
  try {
    await until(`${label} composer`, () => {
      assert.equal(child.exitCode, null, `${label} exited; see ${terminalLog}`);
      const rows = visible();
      if ((activity === "idle" || activity === "done") && screen.modes.bracketedPasteMode &&
          /(?:^|│)\s*›(?:\s*Ask Codex.*)?\s*$/.test(composer()) &&
          rows.toLowerCase().includes(model) && !/model:\s*loading/.test(rows)) return true;
    });
    const prompt = `/plan Catalog probe ${label}`;
    tty.write(`\x1b[200~${prompt}\x1b[201~\r`);
    let retried = false;
    const first = await until(`${label} first model request`, () => {
      assert.equal(child.exitCode, null, `${label} exited; see ${terminalLog}`);
      const first = requests.slice(offset).find((entry) => !entry.title);
      if (first) return first;
      if (!retried && (activity === "idle" || activity === "done") && composer().includes(prompt) &&
          visible().includes("'/plan' is disabled while a task is in progress.")) {
        retried = true;
        tty.write("\r");
      }
    });
    assert.equal(first.route, label, `${label}: first turn request had wrong prompt`);
    assert.equal(first.model, model, `${label}: request did not use ${model}`);
    assert(first.offered.length > 0, `${label}: no tools captured`);
    await until(`${label} reply`, () => visible().includes(`Finished catalog probe ${label}.`) || undefined);
    return { argv: [binary, ...argv], ...first };
  } finally {
    writeFileSync(join(output, `${label}.screen.txt`), visible());
    if (child.exitCode === null) child.kill();
    await child.exited;
    tty.close();
    screen.dispose();
  }
}

const env = setupHome("embedded", `${fixture.url.origin}/v1`);
const plainEnv = setupHome("plain", `${fixture.url.origin}/v1`);
let daemonStarted = false;
try {
  const version = command(env, "version", "--version");
  assert.equal(version, "codex-cli 0.171.0");
  console.log(JSON.stringify({ job: process.env.PROOF_JOB_NAME, pod: process.env.PROOF_POD_NAME, version }));
  const bundled = readCatalog(env, "bundled", "--bundled");
  const own = readCatalog(env, "own");
  assert(own.models.find(({ slug }) => slug === model)?.experimental_supported_tools?.includes(messageAsync),
    `installed catalog did not advertise ${messageAsync} for ${model}`);
  const removals: string[] = [];
  const filtered = { ...own, models: own.models.map((entry) => {
    if (!entry.experimental_supported_tools?.includes(messageAsync)) return entry;
    removals.push(entry.slug);
    return { ...entry, experimental_supported_tools: entry.experimental_supported_tools.filter((tool) => tool !== messageAsync) };
  }) };
  const catalogArgs = catalogSetting(evidence("filtered.json", filtered));
  const ownModels = await modelList(env, "own", []);
  const omitted = ownModels.find((slug) => slug !== model);
  assert(ownModels.includes(model) && omitted, "Need two visible models for the picker control");
  const wrong = evidence("one-model-omitted.json", { ...filtered, models: filtered.models.filter(({ slug }) => slug !== omitted) });
  const wrongModels = await modelList(env, "one-model-omitted", catalogSetting(wrong));
  assert.deepEqual(wrongModels, ownModels.filter((slug) => slug !== omitted), "model/list did not observe the deliberately omitted slug");
  const launchedModels = await modelList(env, "launched", [...questionSetting(false), ...messageOff, ...catalogArgs]);
  const picker = { own: ownModels, launched: launchedModels, omitted, wrong: wrongModels };
  evidence("picker.json", picker);
  console.log(JSON.stringify({ picker, removals, bundledSlugs: bundled.models.map(({ slug }) => slug) }));
  assert.deepEqual(launchedModels, ownModels, "Option (B) changed the visible model list");

  command(plainEnv, "daemon-start", "app-server", "daemon", "start");
  daemonStarted = true;
  const cases = [
    { label: "plain", env: plainEnv, args: [], expected: [ask, askAsync, messageAsync] },
    { label: "no-catalog", env, args: ["--no-daemon", ...questionSetting(false), ...messageOff], expected: [messageAsync] },
    { label: "questions-on", env, args: ["--no-daemon", ...questionSetting(true), ...messageOff, ...catalogArgs], expected: [ask, askAsync] },
    { label: "option-b", env, args: ["--no-daemon", ...questionSetting(false), ...messageOff, ...catalogArgs], expected: [] },
  ];
  const turns = [];
  const failures: string[] = [];
  for (const { label, env, args, expected } of cases) {
    const turn = await firstRequest(env, label, args);
    const matched = turn.offered.map((name) => name.split("/").at(-1)!).filter((name) => [ask, askAsync, messageAsync].includes(name));
    const row = { ...turn, matched, expected };
    turns.push(row);
    console.log(JSON.stringify(row));
    if (JSON.stringify(matched.toSorted()) !== JSON.stringify(expected.toSorted())) {
      failures.push(`${label}: expected ${JSON.stringify(expected)}, observed ${JSON.stringify(matched)}`);
    }
  }
  evidence("report.json", { job: process.env.PROOF_JOB_NAME, version, picker, removals, turns, failures });
  assert.deepEqual(failures, []);
  console.log("PASS: picker control, matching model lists, and all four first tool inventories");
} finally {
  try {
    if (daemonStarted) command(plainEnv, "daemon-stop", "app-server", "daemon", "stop");
  } finally {
    await fixture.stop(true);
  }
}
