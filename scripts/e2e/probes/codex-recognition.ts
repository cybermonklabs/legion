import assert from "node:assert/strict";
import { appendFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, realpathSync, statSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { dirname, join, resolve } from "node:path";
import { markerKey, processInfo, procMarker, witness } from "./codex-recognition-witness";

const [mode, depsArg, outputArg, rootArg, routeArg] = process.argv.slice(2);
assert(depsArg && outputArg, "usage: bun codex-recognition.ts run DEPS_DIR EVIDENCE_DIR");
const deps = resolve(depsArg);
const output = resolve(outputArg);
const driver = import.meta.path;
const witnessFile = join(import.meta.dir, "codex-recognition-witness.ts");
const bun = realpathSync(process.execPath);
const binary = realpathSync(join(deps, "node_modules/@openai/codex-linux-x64/vendor/x86_64-unknown-linux-musl/bin/codex"));
const executable = statSync(binary, { bigint: true });
const identity = `${executable.dev}:${executable.ino}`;
const { Terminal: Screen } = createRequire(join(deps, "package.json"))("@xterm/headless");
const rawFile = join(output, "witnesses.jsonl");
const requestFile = join(output, "model-requests.jsonl");
const runFile = join(output, "run.json");
const model = "standin-model";
const questionTools = ["request_user_input", "request_user_input_async"];
const dims = { cols: 140, rows: 42 };
const disabled = ["--no-daemon", "-c", "tools.experimental_request_user_input.enabled=false"];
const quote = (word: string) => `'${word.replaceAll("'", "'\\''")}'`;
const shell = (...argv: string[]) => argv.map(quote).join(" ");
const witnessCommand = (route: string) => [bun, witnessFile, "shell", rawFile, route, identity];
const json = (file: string, value: unknown) => writeFileSync(file, `${JSON.stringify(value, null, 2)}\n`, { mode: 0o600 });
const append = (file: string, value: unknown) => appendFileSync(file, `${JSON.stringify(value)}\n`, { mode: 0o600 });
const readJsonl = (file: string) => existsSync(file) ? readFileSync(file, "utf8").split("\n").slice(0, -1).map((line) => JSON.parse(line)) : [];

async function until<T>(label: string, probe: () => T | undefined, timeout = 25_000): Promise<T> {
  const deadline = performance.now() + timeout;
  for (;;) {
    const value = probe();
    if (value !== undefined) return value;
    if (performance.now() >= deadline) throw new Error(`Timed out waiting for ${label}`);
    await Bun.sleep(60);
  }
}

function homeEnv(root: string, name: string) {
  const home = join(root, name);
  return {
    PATH: `${dirname(bun)}:${dirname(binary)}:/usr/bin:/bin`,
    HOME: home,
    CODEX_HOME: join(home, "c"),
    TERM: "xterm-256color",
    LANG: "C.UTF-8",
    SHELL: "/bin/bash",
  };
}

function command(root: string, env: Record<string, string>, label: string, ...argv: string[]) {
  const child = Bun.spawnSync([binary, ...argv], { cwd: join(root, "work"), env, timeout: 25_000 });
  const stdout = child.stdout.toString();
  const stderr = child.stderr.toString();
  writeFileSync(join(output, `${label}.log`), stdout + stderr);
  assert.equal(child.exitCode, 0, `${binary} ${argv.join(" ")}\n${stderr}\n${stdout}`);
  return stdout.trim();
}

function setupHome(root: string, name: string, modelUrl: string) {
  const env = homeEnv(root, name);
  const path = env.CODEX_HOME;
  mkdirSync(join(path, "app-server-daemon"), { recursive: true });
  json(join(path, "app-server-daemon/settings.json"), { updater: { autoUpdateEnabled: false } });
  const catalog = join(path, "models.json");
  json(catalog, { models: [{
    slug: model, display_name: model, base_instructions: "You are a scripted probe.",
    supported_in_api: true, visibility: "list", priority: 1, default_reasoning_level: "medium",
    supported_reasoning_levels: [{ effort: "medium", description: "Medium" }],
    shell_type: "unified_exec", support_verbosity: false, tool_mode: "direct",
    experimental_supported_tools: [],
    truncation_policy: { mode: "tokens", limit: 10_000 }, context_window: 64_000,
  }] });
  writeFileSync(join(path, "config.toml"), [
    `model = ${JSON.stringify(model)}`, 'model_provider = "standin"', 'approval_policy = "never"',
    'sandbox_mode = "danger-full-access"', 'check_for_update_on_startup = false',
    `model_catalog_json = ${JSON.stringify(catalog)}`, '[analytics]', 'enabled = false',
    '[model_providers.standin]', 'name = "standin"', `base_url = ${JSON.stringify(modelUrl)}`,
    'wire_api = "responses"', 'experimental_bearer_token = "synthetic-local-only"',
    'requires_openai_auth = false', `[projects.${JSON.stringify(join(root, "work"))}]`,
    'trust_level = "trusted"', '[mcp_servers.probeconfig]', `command = ${JSON.stringify(bun)}`,
    `args = ${JSON.stringify([witnessFile, "mcp", rawFile, "config", identity])}`,
    `env_vars = ${JSON.stringify([markerKey])}`, '',
  ].join("\n"), { mode: 0o600 });
  command(root, env, `market-${name}`, "plugin", "marketplace", "add", join(root, "market"));
  command(root, env, `plugin-${name}`, "plugin", "add", "recognition@recognition-probe");
  return env;
}

function setupMarket(root: string) {
  const market = join(root, "market");
  mkdirSync(join(market, ".agents/plugins"), { recursive: true });
  mkdirSync(join(market, "plugins/recognition/.codex-plugin"), { recursive: true });
  json(join(market, ".agents/plugins/marketplace.json"), {
    name: "recognition-probe",
    plugins: [{ name: "recognition", source: { source: "local", path: "./plugins/recognition" } }],
  });
  json(join(market, "plugins/recognition/.codex-plugin/plugin.json"), {
    name: "recognition", version: "1.0.0", description: "Record MCP process ancestry",
    mcpServers: { probeplugin: { command: bun, args: [witnessFile, "mcp", rawFile, "plugin", identity] } },
  });
}

function modelServer() {
  let serial = 0;
  return Bun.serve({ hostname: "127.0.0.1", port: 0, async fetch(request) {
    if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/responses")
      return new Response("Fixture accepts only Responses POST", { status: 404 });
    const body = await request.json();
    const input = body.input ?? [];
    const title = body.text?.format?.type === "json_schema";
    const latest = JSON.stringify(input.findLast((entry: { role: string }) => entry.role === "user")?.content) ?? "";
    const route = title ? undefined : /\bRecognition probe ([a-z-]+)\b/.exec(latest)?.[1];
    const tools: { name: string; tools?: { name: string }[] }[] = body.tools ?? [];
    const offered = tools.flatMap((tool) => tool.tools ? tool.tools.map(({ name }) => `${tool.name}/${name}`) : [tool.name])
      .filter((name) => typeof name === "string");
    const number = ++serial;
    let item: object | undefined;
    if (route) {
      append(requestFile, { route, number, offered, session: request.headers.get("session_id") });
      for (const [step, name] of ["exec_command", "witness_plugin", "witness_config"].entries()) {
        const callId = `call_${route}_${step}`;
        if (input.some((entry: { call_id: string; type: string }) => entry.call_id === callId && entry.type === "function_call_output")) continue;
        const target = offered.find((entry) => entry === name || entry.endsWith(`/${name}`) || entry.endsWith(`__${name}`));
        if (!target) {
          append(requestFile, { route, missing: name, offered });
          continue;
        }
        const [namespace, tool] = target.split("/");
        const args = step === 0 ? { cmd: shell(...witnessCommand(`${route}/model`)), login: false } : { route };
        item = { type: "function_call", id: `fc_${number}`, call_id: callId, name: tool ?? namespace, ...(tool ? { namespace } : {}), arguments: JSON.stringify(args) };
        break;
      }
    }
    item ??= { type: "message", role: "assistant", id: `msg_${number}`, status: "completed", phase: "final_answer",
      content: [{ type: "output_text", annotations: [], text: title ? '{"title":"Recognition probe"}' : `Finished probe ${route ?? "setup"}.` }],
    };
    const id = `resp_${number}`;
    const events = [
      { type: "response.created", response: { id } },
      { type: "response.output_item.done", item },
      { type: "response.completed", response: { id, usage: {
        input_tokens: 1, input_tokens_details: { cached_tokens: 0 }, output_tokens: 1,
        output_tokens_details: { reasoning_tokens: 0 }, total_tokens: 2,
      } } },
    ];
    return new Response(events.map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`).join(""), { headers: { "content-type": "text/event-stream" } });
  } });
}

function terminal(root: string, env: Record<string, string>, label: string, args: string[]) {
  const screen = new Screen({ ...dims, allowProposedApi: true });
  const witnessOffset = readJsonl(rawFile).length;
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
  const child = Bun.spawn([binary, "--no-alt-screen", ...args], {
    cwd: join(root, "work"), env, detached: true, terminal: tty,
  });
  function visible() {
    const buffer = screen.buffer.active;
    return Array.from({ length: dims.rows }, (_, row) => buffer.getLine(buffer.baseY + row)?.translateToString(true) ?? "").join("\n");
  }
  function composerLine() {
    const buffer = screen.buffer.active;
    return buffer.getLine(buffer.baseY + buffer.cursorY)?.translateToString(true) ?? "";
  }
  async function ready() {
    await until(`${label} composer`, () => {
      assert.equal(child.exitCode, null, `${label} exited; see ${terminalLog}`);
      const line = composerLine();
      const rows = visible();
      if ((activity === "idle" || activity === "done") && screen.modes.bracketedPasteMode && /(?:^|│)\s*›(?:\s*Ask Codex.*)?\s*$/.test(line) && rows.includes(model) && !/model:\s*loading/.test(rows)) return true;
    });
  }
  async function send(text: string) {
    await ready();
    append(join(output, `${label}.input.jsonl`), { text });
    if (text.startsWith("!")) {
      tty.write("!");
      text = text.slice(1);
    }
    tty.write(`\x1b[200~${text}\x1b[201~\r`);
  }
  async function sendPlan(route: string) {
    const text = `/plan Recognition probe ${route}`;
    let retried = false;
    await send(text);
    await until(`${route} first model request`, () => {
      if (readJsonl(requestFile).some((row) => row.route === route && row.number)) return true;
      if (!retried && (activity === "idle" || activity === "done") && composerLine().includes(text) &&
          visible().includes("'/plan' is disabled while a task is in progress.")) {
        retried = true;
        append(join(output, `${label}.input.jsonl`), { text, retry: "Codex kept the rejected prompt" });
        tty.write("\r");
      }
    });
  }
  async function close() {
    writeFileSync(join(output, `${label}.screen.txt`), visible());
    if (child.exitCode === null) child.kill();
    await child.exited;
    tty.close();
    screen.dispose();
  }
  return { child, close, ready, send, sendPlan, visible, witnessOffset };
}

function doneThread(env: Record<string, string>, route: string) {
  for (const name of new Bun.Glob("sessions/**/*.jsonl").scanSync(env.CODEX_HOME)) {
    const rows = readJsonl(join(env.CODEX_HOME, name));
    const finish = rows.findIndex(({ type, payload }) => type === "response_item" && payload.role === "assistant" && payload.content?.some(({ text }: { text: string }) => text === `Finished probe ${route}.`));
    if (finish >= 0 && rows.slice(finish + 1).some(({ type, payload }) => type === "event_msg" && payload.type === "task_complete"))
      return rows.find(({ type }) => type === "session_meta")?.payload.id;
  }
}

type Terminal = {
  child: { pid: number };
  close(): Promise<void>;
  send(text: string): Promise<void>;
  sendPlan(route: string): Promise<void>;
  ready(): Promise<void>;
  visible(): string;
  witnessOffset: number;
};
async function mcpReady(route: string, offset: number) {
  await until(`${route} MCP tool lists`, () => {
    const rows = readJsonl(rawFile).slice(offset);
    if (["config", "plugin"].every((server) => rows.some((row) =>
      row.route === server && row.event === "listed" && rows.some((start) =>
        start.pid === row.pid && start.event === "start"
      )
    ))) return true;
  });
}

async function turn(tui: Terminal, env: Record<string, string>, route: string, offset = tui.witnessOffset) {
  await mcpReady(route, offset);
  await tui.sendPlan(route);
  const thread = await until(`${route} completed rollout`, () => doneThread(env, route));
  append(join(output, "threads.jsonl"), { route, thread });
  await tui.send(`!${shell(...witnessCommand(`${route}/person`))}`);
  await until(`${route} ! shell witness`, () => readJsonl(rawFile).find((row) => row.route === `${route}/person`));
  return thread;
}

async function plain(root: string, env: Record<string, string>, route: string, args: string[]) {
  const tui = terminal(root, env, route, args);
  try {
    await turn(tui, env, route);
  } finally {
    await tui.close();
  }
}

async function rpc(root: string, env: Record<string, string>) {
  const child = Bun.spawn([binary, "app-server", "--stdio"], {
    cwd: join(root, "work"), env, stdin: "pipe", stdout: "pipe", stderr: Bun.file(join(output, "rpc.stderr")),
  });
  const pending = new Map<number, { result?: { exitCode: number }; error?: object }>();
  const lines = (async () => {
    const decoder = new TextDecoder();
    let buf = "";
    for await (const chunk of child.stdout) {
      buf += decoder.decode(chunk, { stream: true });
      const current = buf.split("\n");
      buf = current.pop() ?? "";
      for (const line of current) {
        appendFileSync(join(output, "rpc.jsonl"), `${line}\n`);
        const packet = JSON.parse(line);
        if (typeof packet.id === "number") pending.set(packet.id, packet);
      }
    }
  })();
  const send = (packet: object) => child.stdin.write(`${JSON.stringify(packet)}\n`);
  const request = async (id: number, method: string, params: object) => {
    send({ id, method, params });
    await child.stdin.flush();
    const response = await until(method, () => pending.get(id));
    assert(!response.error, `${method}: ${JSON.stringify(response.error)}`);
    return response.result;
  };
  try {
    await request(1, "initialize", { clientInfo: { name: "recognition_probe", version: "1" }, capabilities: { experimentalApi: true } });
    send({ method: "initialized", params: {} });
    const params = { cwd: join(root, "work"), sandboxPolicy: { type: "dangerFullAccess" } };
    assert.equal((await request(2, "command/exec", { ...params, command: witnessCommand("rpc/command") }))?.exitCode, 0);
    const { marker } = JSON.parse(readFileSync(join(output, "launcher.json"), "utf8"));
    assert.equal((await request(3, "command/exec", { ...params, command: witnessCommand("rpc/copied-marker"), env: { [markerKey]: marker } }))?.exitCode, 0);
  } finally {
    child.stdin.end();
    if (child.exitCode === null) child.kill();
    await child.exited;
    await lines;
  }
}

function finish() {
  const launcher = JSON.parse(readFileSync(join(output, "launcher.json"), "utf8"));
  const run = JSON.parse(readFileSync(runFile, "utf8"));
  const samples = readJsonl(rawFile);
  const requests = readJsonl(requestFile);
  const threads = readJsonl(join(output, "threads.jsonl"));
  const accepts = (row: typeof samples[number], record = launcher) =>
    row.nearest?.pid === record.pid && row.nearest?.start === record.start &&
    row.nearest?.identity === record.identity && row.nearestMarker === record.marker &&
    (row.marker === null || row.marker === record.marker);
  const rows = [];
  const failures = readJsonl(join(output, "driver-errors.jsonl")).map(({ stage, error }) => `${stage}: ${error}`);
  for (const [route, expected] of [["plain", false], ["launched", true], ["resumed", true], ["forked", true], ["nested-daemon", false], ["nested-embedded", false]] as const) {
    for (const operation of ["model", "person", "plugin", "config"]) {
      const found = samples.find((row) => row.route === `${route}/${operation}`);
      if (!found) { failures.push(`missing ${route}/${operation}`); continue; }
      for (const event of found.event === "call" ? ["start", "call"] : ["exec"]) {
        const row = event === "start" ? samples.find((start) => start.pid === found.pid && start.event === "start") : found;
        if (!row) { failures.push(`missing ${found.route} MCP start`); continue; }
        const accepted = accepts(row);
        rows.push({ ...row, route: found.route, run: run.job, accepted });
        if (accepted !== expected) failures.push(`${found.route}/${event} accepted=${accepted}, expected ${expected}`);
      }
    }
  }
  for (const route of ["rpc/command", "rpc/copied-marker"]) {
    const row = samples.find((sample) => sample.route === route);
    if (!row) { failures.push(`missing ${route}`); continue; }
    rows.push({ ...row, run: run.job, accepted: accepts(row) });
    if (accepts(row)) failures.push(`${route} unexpectedly accepted`);
  }
  const copied = rows.find((row) => row.route === "rpc/copied-marker");
  if (copied?.marker !== launcher.marker) failures.push("copied marker did not reach RPC command");
  const nestedClients = readJsonl(join(output, "nested-clients.jsonl"));
  for (const route of ["nested-daemon", "nested-embedded"]) {
    const client = nestedClients.find((entry) => entry.route === route);
    if (client?.marker !== launcher.marker || client?.outer?.pid !== launcher.pid)
      failures.push(`${route}: nested client did not inherit the live launcher marker`);
  }
  const questions = [];
  for (const [route, syncOffered] of [["plain", true], ["launched", false], ["resumed", false], ["forked", false], ["nested-daemon", true], ["nested-embedded", true]] as const) {
    const first = requests.find((request) => request.route === route && request.number);
    if (!first) { failures.push(`missing first model request for ${route}`); continue; }
    const offered = first.offered.filter((name: string) => questionTools.includes(name.split("/").at(-1) ?? ""));
    questions.push({ route, run: run.job, request: first.number, offered });
    if (offered.includes(questionTools[0]) !== syncOffered || (!syncOffered && offered.includes(questionTools[1]))) failures.push(`${route}: question tools ${JSON.stringify(offered)}`);
  }
  if (requests.some((request) => request.missing)) failures.push("fixture could not find required tools");
  const threadId = (route: string) => threads.find((entry) => entry.route === route)?.thread;
  if (!threadId("launched") || threadId("launched") !== threadId("resumed") || !threadId("forked") || threadId("forked") === threadId("resumed")) failures.push("resume/fork rollout IDs did not prove the thread transition");
  const positive = rows.find((row) => row.route === "launched/model");
  const staleRecordRefused = !!positive && !accepts(positive, { ...launcher, start: String(Number(launcher.start) + 1) });
  if (!staleRecordRefused) failures.push("stale start-time control failed");
  json(join(output, "report.json"), { ...run, launcher, nestedClients, threads, rows, questions, staleRecordRefused, failures });
  for (const row of rows) console.log(JSON.stringify({ route: row.route, event: row.event, run: row.run, marker: row.marker, nearestMarker: row.nearestMarker, thread: row.thread, call: row.call, chain: row.ancestry.map((entry: { pid: number; comm: string; executable: string | null }) => `${entry.pid}:${entry.executable ? entry.executable.split("/").at(-1) : entry.comm}`), nearest: row.nearest?.pid, accepted: row.accepted }));
  for (const question of questions) console.log(JSON.stringify(question));
  assert.equal(failures.length, 0, failures.join("\n"));
}

if (mode === "nested") {
  assert(rootArg && (routeArg === "nested-embedded" || routeArg === "nested-daemon"));
  const env = { ...process.env, ...homeEnv(rootArg, "shared") } as Record<string, string>;
  const tui = terminal(rootArg, env, routeArg, routeArg === "nested-embedded" ? ["--no-daemon"] : []);
  try {
    const before = witness(rawFile, `${routeArg}/outer-shell`, "spawn", identity);
    const child = await until(`${routeArg} native executable`, () => {
      const info = processInfo(tui.child.pid);
      if (info.identity === identity) return info;
    });
    append(join(output, "nested-clients.jsonl"), { route: routeArg, child, outer: before.nearest, marker: procMarker(child.pid) });
    await turn(tui, env, routeArg);
  } finally {
    await tui.close();
    writeFileSync(join(output, `${routeArg}.done`), "done\n");
  }
} else if (mode === "run") {
  assert(process.env.PROOF_JOB_NAME, "run the probe in a build service job");
  mkdirSync(output, { recursive: true });
  const root = mkdtempSync("/work/tmp/cxr.");
  mkdirSync(join(root, "work"));
  const version = command(root, homeEnv(root, "version"), "version", "--version");
  assert.equal(version, "codex-cli 0.171.0");
  json(runFile, { job: process.env.PROOF_JOB_NAME, pod: process.env.PROOF_POD_NAME, version });
  setupMarket(root);
  const fixture = modelServer();
  const modelUrl = `${fixture.url.origin}/v1`;
  const shared = setupHome(root, "shared", modelUrl);
  const embedded = setupHome(root, "embedded", modelUrl);
  const marker = crypto.randomUUID();
  let launched: Terminal | undefined;
  try {
    command(root, shared, "daemon-start", "app-server", "daemon", "start");
    await plain(root, shared, "plain", []).catch((error) => {
      append(join(output, "driver-errors.jsonl"), { stage: "plain", error: String(error) });
    });
    launched = terminal(root, { ...embedded, [markerKey]: marker }, "launcher", disabled);
    const proc = await until("launcher native executable", () => {
      const info = processInfo(launched!.child.pid);
      if (info.identity === identity) return info;
    });
    json(join(output, "launcher.json"), { ...proc, marker });
    await rpc(root, shared).catch((error) => {
      append(join(output, "driver-errors.jsonl"), { stage: "command/exec", error: String(error) });
    });
    const launchedThread = await turn(launched, embedded, "launched");
    for (const nested of ["nested-daemon", "nested-embedded"]) {
      await launched.send(`!${shell(bun, driver, "nested", deps, output, root, nested)}`);
      await until(`${nested} driver`, () => existsSync(join(output, `${nested}.done`)) || undefined, 65_000);
    }
    const beforeNew = readJsonl(rawFile).length;
    await launched.send("/new");
    await mcpReady("new embedded thread", beforeNew);
    const beforeResume = readJsonl(rawFile).length;
    await launched.send(`/resume ${launchedThread}`);
    assert.equal(await turn(launched, embedded, "resumed", beforeResume), launchedThread, "resume must return to the original thread");
    const beforeFork = readJsonl(rawFile).length;
    await launched.send("/fork");
    await until("fork confirmation", () => launched!.visible().includes("Fork created. You can continue here.") || undefined);
    await turn(launched, embedded, "forked", beforeFork);
  } finally {
    await launched?.close();
    command(root, shared, "daemon-stop", "app-server", "daemon", "stop");
    await fixture.stop(true);
  }
  finish();
} else {
  throw new Error(`Unknown mode ${mode}`);
}
