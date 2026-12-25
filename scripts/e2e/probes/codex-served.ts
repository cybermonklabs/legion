import assert from "node:assert/strict";
import { appendFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, realpathSync, statSync, unlinkSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { dirname, join, resolve } from "node:path";
import { createInterface } from "node:readline";
import { Readable } from "node:stream";
import { markerKey, processInfo, procMarker, witness } from "./codex-served-witness";
import type { ProcessInfo } from "./codex-served-witness";
import { wire } from "./codex-served-wire";
import type { Capture } from "./codex-served-wire";

const [mode, depsArg, outputArg, rootArg, routeArg] = process.argv.slice(2);
assert(depsArg && outputArg, "usage: bun codex-served.ts run DEPS_DIR EVIDENCE_DIR");
const deps = resolve(depsArg);
const output = resolve(outputArg);
const bun = realpathSync(process.execPath);
const witnessFile = join(import.meta.dir, "codex-served-witness.ts");
const binary = realpathSync(join(deps, "node_modules/@openai/codex-linux-x64/vendor/x86_64-unknown-linux-musl/bin/codex"));
const executable = statSync(binary, { bigint: true });
const identity = `${executable.dev}:${executable.ino}`;
const { Terminal: Screen } = createRequire(join(deps, "package.json"))("@xterm/headless");
const { tap, rpc } = wire(deps, output);
const rawFile = join(output, "witnesses.jsonl");
const model = "gpt-6.2-sol";
const syncAsk = "request_user_input";
const asyncAsk = "request_user_input_async";
const asyncMessage = "send_message_to_user_async";
const nativeTools = [syncAsk, asyncAsk, asyncMessage];
const dims = { cols: 140, rows: 42 };
const quote = (word: string) => `'${word.replaceAll("'", "'\\''")}'`;
const shell = (...argv: string[]) => argv.map(quote).join(" ");
const witnessCommand = (route: string) => [bun, witnessFile, "shell", rawFile, route, identity];
const questionSetting = (enabled: boolean) => ["-c", `tools.experimental_request_user_input.enabled=${enabled}`];
const messageOff = ["-c", "features.send_message_to_user_async=false"];
const catalogSetting = (path: string) => ["-c", `model_catalog_json=${JSON.stringify(path)}`];
const recognitionRoutes = ["plain", "start", "resume", "fork", "new", "nested-shared", "nested-embedded"];

type Env = Record<string, string>;
type CatalogModel = { slug: string; experimental_supported_tools: string[] } & Record<string, unknown>;
type Catalog = { models: CatalogModel[] } & Record<string, unknown>;
type ModelList = { data: { id: string; model: string; hidden: boolean }[]; nextCursor: string | null };
type Launcher = ProcessInfo & { marker: string };
type Sample = {
  route: string; event: string; pid: number; ancestry: ProcessInfo[]; ancestryError: string | null;
  nearest: ProcessInfo | null; marker: string | null; nearestMarker: string | null; thread: string | null; call: string | null;
};
type OfferedTool = { type: string; name?: string; tools?: OfferedTool[] };
type ResponseInput = { type: string; role?: string; content?: unknown; tools?: OfferedTool[] };
type RequestRecord = {
  number: number; route?: string; model: string; title: boolean; session: string | null;
  topLevelTools: OfferedTool[] | null; additionalTools: ResponseInput[]; offered: string[];
};
type Terminal = {
  child: { pid: number }; ready(): Promise<true>; close(): Promise<void>;
  send(text: string): Promise<void>; sendPlan(route: string): Promise<void>; visible(): string;
};

function evidence(name: string, value: unknown) {
  const path = join(output, name);
  writeFileSync(path, `${JSON.stringify(value, null, 2)}\n`, { mode: 0o600 });
  return path;
}

function append(file: string, value: unknown) {
  appendFileSync(join(output, file), `${JSON.stringify(value)}\n`, { mode: 0o600 });
}

function samples(): Sample[] {
  if (!existsSync(rawFile)) return [];
  return readFileSync(rawFile, "utf8").split("\n").slice(0, -1).map((line) => JSON.parse(line));
}

async function until<T>(label: string, probe: () => T | undefined, timeout = 25_000): Promise<T> {
  const deadline = performance.now() + timeout;
  for (;;) {
    const value = probe();
    if (value !== undefined) return value;
    if (performance.now() >= deadline) throw new Error(`Timed out waiting for ${label}`);
    await Bun.sleep(60);
  }
}

function homeEnv(root: string, name: string): Env {
  const home = join(root, name);
  return {
    PATH: `${dirname(bun)}:${dirname(binary)}:/usr/bin:/bin`, HOME: home, CODEX_HOME: join(home, "c"),
    TERM: "xterm-256color", LANG: "C.UTF-8", SHELL: "/bin/bash", TMPDIR: "/work/tmp",
  };
}

function command(root: string, env: Env, label: string, ...args: string[]) {
  const argv = [binary, ...args];
  append("launches.jsonl", { label, argv, codexHome: env.CODEX_HOME });
  const child = Bun.spawnSync(argv, { cwd: join(root, "work"), env, timeout: 25_000 });
  const stdout = child.stdout.toString();
  const stderr = child.stderr.toString();
  writeFileSync(join(output, `${label}.log`), stdout + stderr);
  assert.equal(child.exitCode, 0, `${argv.join(" ")}\n${stderr}\n${stdout}`);
  return stdout.trim();
}

function setupHome(root: string, name: string, modelUrl: string, mcp: boolean) {
  const env = homeEnv(root, name);
  const path = env.CODEX_HOME;
  mkdirSync(join(path, "app-server-daemon"), { recursive: true });
  writeFileSync(join(path, "app-server-daemon/settings.json"), '{"updater":{"autoUpdateEnabled":false}}\n');
  writeFileSync(join(path, "config.toml"), [
    `model = ${JSON.stringify(model)}`, 'model_provider = "standin"', 'approval_policy = "never"',
    'sandbox_mode = "danger-full-access"', 'check_for_update_on_startup = false',
    '[analytics]', 'enabled = false', '[model_providers.standin]', 'name = "standin"',
    `base_url = ${JSON.stringify(modelUrl)}`, 'wire_api = "responses"',
    'experimental_bearer_token = "synthetic-local-only"', 'requires_openai_auth = false',
    `[projects.${JSON.stringify(join(root, "work"))}]`, 'trust_level = "trusted"',
    ...(mcp ? ['[mcp_servers.probeconfig]', `command = ${JSON.stringify(bun)}`,
      `args = ${JSON.stringify([witnessFile, "mcp", rawFile, "config", identity])}`,
      `env_vars = ${JSON.stringify([markerKey])}`] : []), '',
  ].join("\n"), { mode: 0o600 });
  if (mcp) {
    command(root, env, `market-${name}`, "plugin", "marketplace", "add", join(root, "market"));
    command(root, env, `plugin-${name}`, "plugin", "add", "recognition@recognition-probe");
  }
  return env;
}

function setupMarket(root: string) {
  const market = join(root, "market");
  mkdirSync(join(market, ".agents/plugins"), { recursive: true });
  mkdirSync(join(market, "plugins/recognition/.codex-plugin"), { recursive: true });
  writeFileSync(join(market, ".agents/plugins/marketplace.json"), JSON.stringify({
    name: "recognition-probe",
    plugins: [{ name: "recognition", source: { source: "local", path: "./plugins/recognition" } }],
  }));
  writeFileSync(join(market, "plugins/recognition/.codex-plugin/plugin.json"), JSON.stringify({
    name: "recognition", version: "1.0.0", description: "Record MCP process ancestry",
    mcpServers: { probeplugin: { command: bun, args: [witnessFile, "mcp", rawFile, "plugin", identity] } },
  }));
}

const requests: RequestRecord[] = [];

function modelServer() {
  const issuedCalls = new Set<string>();
  return Bun.serve({ hostname: "127.0.0.1", port: 0, async fetch(request) {
    if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/responses") {
      return new Response("Fixture accepts only Responses POST", { status: 404 });
    }
    const body = await request.json();
    const input: ResponseInput[] = body.input ?? [];
    const title = body.text?.format?.type === "json_schema";
    const latest = JSON.stringify(input.findLast((entry) => entry.role === "user")?.content) ?? "";
    const route = title ? undefined : /\bServed probe ([a-z-]+)\b/.exec(latest)?.[1];
    const topLevelTools: OfferedTool[] | null = body.tools ?? null;
    const additionalTools = input.filter((entry) => entry.type === "additional_tools");
    const tools = [...(topLevelTools ?? []), ...additionalTools.flatMap((entry) => entry.tools ?? [])];
    const offered = tools.flatMap((tool) => tool.tools
      ? tool.tools.map((entry) => `${tool.name}/${entry.name ?? entry.type}`)
      : [tool.name ?? tool.type]);
    const number = requests.length + 1;
    const record = { number, route, model: body.model, title, session: request.headers.get("session_id"), topLevelTools, additionalTools, offered };
    requests.push(record);
    append("model-requests.jsonl", record);
    let item: object;
    if (route && recognitionRoutes.includes(route) && !issuedCalls.has(route)) {
      issuedCalls.add(route);
      const script = [
        `text(await tools.exec_command(${JSON.stringify({ cmd: shell(...witnessCommand(`${route}/model`)), login: false })}));`,
        `text(await tools.mcp__probeplugin__witness_plugin(${JSON.stringify({ route })}));`,
        `text(await tools.mcp__probeconfig__witness_config(${JSON.stringify({ route })}));`,
      ].join("\n");
      item = { type: "custom_tool_call", id: `fc_${number}`, call_id: `call_${route}`, name: "exec", namespace: "functions", input: script };
    } else {
      item = { type: "message", role: "assistant", id: `msg_${number}`, status: "completed", phase: "final_answer",
        content: [{ type: "output_text", annotations: [], text: title ? '{"title":"Served probe"}' : `Finished probe ${route ?? "setup"}.` }],
      };
    }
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

function terminal(root: string, env: Env, label: string, args: string[]): Terminal {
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
  const argv = [binary, "--no-alt-screen", ...args];
  const child = Bun.spawn(argv, { cwd: join(root, "work"), env, detached: true, terminal: tty });
  append("launches.jsonl", { label, argv, pid: child.pid, codexHome: env.CODEX_HOME });
  function visible() {
    const buffer = screen.buffer.active;
    return Array.from({ length: dims.rows }, (_, row) => buffer.getLine(buffer.baseY + row)?.translateToString(true) ?? "").join("\n");
  }
  const composer = () => screen.buffer.active.getLine(screen.buffer.active.baseY + screen.buffer.active.cursorY)?.translateToString(true) ?? "";
  async function ready() {
    return until(`${label} composer`, () => {
      assert.equal(child.exitCode, null, `${label} exited; see ${terminalLog}`);
      const rows = visible();
      if ((activity === "idle" || activity === "done") && screen.modes.bracketedPasteMode &&
          /(?:^|│)\s*›(?:\s*Ask Codex.*)?\s*$/.test(composer()) && rows.toLowerCase().includes(model) &&
          !/model:\s*loading/.test(rows)) return true;
    });
  }
  async function send(text: string) {
    await ready();
    append(`${label}.input.jsonl`, { text });
    if (text.startsWith("!")) {
      tty.write("!");
      text = text.slice(1);
    }
    tty.write(`\x1b[200~${text}\x1b[201~\r`);
  }
  async function sendPlan(route: string) {
    const text = `/plan Served probe ${route}`;
    let retried = false;
    await send(text);
    await until(`${route} reply`, () => {
      assert.equal(child.exitCode, null, `${label} exited; see ${terminalLog}`);
      if (visible().includes(`Finished probe ${route}.`)) return true;
      if (!retried && (activity === "idle" || activity === "done") && composer().includes(text) &&
          visible().includes("'/plan' is disabled while a task is in progress.")) {
        retried = true;
        append(`${label}.input.jsonl`, { text, retry: "Codex kept the rejected prompt" });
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
  return { child, close, ready, send, sendPlan, visible };
}

async function mcpReady(route: string, offset: number) {
  await until(`${route} MCP tool lists`, () => {
    const rows = samples().slice(offset);
    if (["config", "plugin"].every((server) => rows.some((row) => row.route === server && row.event === "listed"))) return true;
  });
}

async function recognitionTurn(tui: Terminal, route: string) {
  await tui.sendPlan(route);
  await tui.send(`!${shell(...witnessCommand(`${route}/person`))}`);
  await until(`${route} ! command`, () => samples().find((row) => row.route === `${route}/person`));
}

function firstRequest(route: string, expected: string[]) {
  const first = requests.find((row) => row.route === route && !row.title);
  assert(first && first.offered.length > 0, `${route}: missing first turn tool inventory`);
  assert.equal(first.model, model, `${route}: first request had the wrong model`);
  assert(first.additionalTools.length > 0, `${route}: missing Responses Lite additional_tools item`);
  const seen = first.offered.map((name) => name.split("/").at(-1)!).filter((name) => nativeTools.includes(name));
  const row = { route, model: first.model, number: first.number, session: first.session, expected, seen,
    topLevelCount: first.topLevelTools?.length ?? 0, additionalToolsCount: first.additionalTools.reduce((count, item) => count + (item.tools?.length ?? 0), 0) };
  append("settings.jsonl", row);
  console.log(JSON.stringify(row));
  assert.deepEqual(seen.toSorted(), expected.toSorted(), `${route}: native tools differed`);
  return row;
}

async function server(root: string, label: string, env: Env, args: string[], marker?: string, managedDir?: string) {
  const socket = join(root, `${label}.sock`);
  const appArgv = [binary, "app-server", "--listen", `unix://${socket}`, ...args];
  let argv = appArgv;
  if (managedDir) {
    const control = join(deps, "managed-control");
    env = { ...env, LD_LIBRARY_PATH: join(control, "usr/lib/x86_64-linux-gnu") };
    argv = [join(control, "usr/bin/proot"), "-b", `${managedDir}:/etc/codex`, ...appArgv];
    const testFile = join(managedDir, "mount-control");
    writeFileSync(testFile, "served managed config control\n");
    const view = Bun.spawnSync([...argv.slice(0, 3), "/bin/cat", "/etc/codex/mount-control"], { env, timeout: 10_000 });
    assert.equal(view.stdout.toString().trim(), "served managed config control", view.stderr.toString());
  }
  const child = Bun.spawn(argv, {
    cwd: join(root, "work"), env: marker ? { ...env, [markerKey]: marker } : env,
    stdin: "ignore", stdout: Bun.file(join(output, `${label}.server.out`)), stderr: Bun.file(join(output, `${label}.server.err`)),
  });
  append("launches.jsonl", { label, argv, pid: child.pid, codexHome: env.CODEX_HOME });
  async function close() {
    if (child.exitCode === null) child.kill(managedDir ? "SIGQUIT" : "SIGTERM");
    await child.exited;
  }
  try {
    await until(`${label} app-server socket`, () => {
      assert.equal(child.exitCode, null, `${label} server exited; see ${label}.server.err`);
      if (existsSync(socket)) return true;
    });
    const record = marker ? { ...processInfo(child.pid), marker } : undefined;
    if (record) {
      assert.equal(record.identity, identity);
      assert.equal(procMarker(record.pid), marker);
      evidence("launcher.json", record);
    }
    return { socket, record, close };
  } catch (error) {
    await close();
    throw error;
  }
}

async function threadReply(packets: Capture[], method: string, offset = 0) {
  return until(`${method} response`, () => {
    const request = packets.slice(offset).find((entry) => entry.direction === "client" &&
      entry.packet.method === method && entry.packet.params?.ephemeral !== true);
    if (!request) return;
    const response = packets.slice(offset).find((entry) => entry.direction === "server" &&
      entry.connection === request.connection && entry.packet.id === request.packet.id && !entry.packet.method);
    if (response) {
      assert(!response.packet.error, `${method}: ${JSON.stringify(response.packet.error)}`);
      const result = response.packet.result;
      assert(result && typeof result === "object" && "thread" in result &&
        result.thread && typeof result.thread === "object" && "id" in result.thread && typeof result.thread.id === "string",
      `${method}: response lacked a thread ID`);
      return result.thread.id;
    }
  });
}

async function transition(tui: Terminal, packets: Capture[], text: string, method: string) {
  const offset = packets.length;
  await tui.send(text);
  return threadReply(packets, method, offset);
}

function checkThread(packets: Capture[], route: string, id: string) {
  const turn = packets.find((entry) => entry.direction === "client" && entry.packet.method === "turn/start" &&
    JSON.stringify(entry.packet.params?.input ?? []).includes(`Served probe ${route}`));
  assert.equal(turn?.packet.params?.threadId, id, `${route}: terminal sent the turn to a different thread`);
  for (const operation of ["model", "person"]) {
    assert.equal(samples().find((row) => row.route === `${route}/${operation}`)?.thread, id,
      `${route}/${operation}: witness did not run on the served thread`);
  }
  append("threads.jsonl", { route, id });
}

async function modelList(label: string, socket: string, includeHidden = false) {
  const peer = await rpc(label, socket);
  try {
    const result = await peer.request("model/list", { includeHidden });
    assert(result && typeof result === "object" && "data" in result && Array.isArray(result.data) &&
      "nextCursor" in result && result.data.every((item: unknown) =>
        item && typeof item === "object" && "model" in item && typeof item.model === "string"),
    `${label}: malformed model/list response`);
    const listing = result as ModelList;
    assert.equal(listing.nextCursor, null, `${label}: model/list was paginated`);
    assert(listing.data.length > 1 && listing.data.some((item) => item.model === model), `${label}: invalid catalog`);
    evidence(`${label}.model-list.json`, listing);
    return listing;
  } finally {
    peer.close();
  }
}

async function standalone(root: string, env: Env, launcher: Launcher) {
  const argv = [binary, "app-server", "--stdio"];
  const child = Bun.spawn(argv, { cwd: join(root, "work"), env, stdin: "pipe", stdout: "pipe", stderr: Bun.file(join(output, "stdio.err")) });
  append("launches.jsonl", { label: "stdio", argv, pid: child.pid, codexHome: env.CODEX_HOME });
  const lines = createInterface({ input: Readable.fromWeb(child.stdout) });
  const pending = new Map<number, { result?: { exitCode?: number }; error?: unknown }>();
  lines.on("line", (line) => {
    const packet = JSON.parse(line);
    append("stdio.rpc.jsonl", packet);
    if (typeof packet.id === "number") pending.set(packet.id, packet);
  });
  async function request(id: number, method: string, params: object) {
    child.stdin.write(`${JSON.stringify({ id, method, params })}\n`);
    await child.stdin.flush();
    const response = await until(method, () => pending.get(id));
    assert(!response.error, `${method}: ${JSON.stringify(response.error)}`);
    return response.result;
  }
  try {
    await request(1, "initialize", { clientInfo: { name: "served_probe", version: "1" }, capabilities: { experimentalApi: true } });
    child.stdin.write('{"method":"initialized","params":{}}\n');
    const params = { cwd: join(root, "work"), sandboxPolicy: { type: "dangerFullAccess" } };
    assert.equal((await request(2, "command/exec", { ...params, command: witnessCommand("stdio/command") }))?.exitCode, 0);
    assert.equal((await request(3, "command/exec", { ...params, command: witnessCommand("stdio/copied-marker"), env: { [markerKey]: launcher.marker } }))?.exitCode, 0);
  } finally {
    child.stdin.end();
    if (child.exitCode === null) child.kill();
    await child.exited;
    lines.close();
  }
}

function reportRecognition(launcher: Launcher, remote: ProcessInfo) {
  const observed = samples();
  const accepts = (row: Sample, record: Launcher) => row.nearest?.pid === record.pid && row.nearest.start === record.start &&
    row.nearest.identity === record.identity && row.nearestMarker === record.marker && (row.marker === null || row.marker === record.marker);
  const rows = [];
  for (const route of recognitionRoutes) {
    const accepted = ["start", "resume", "fork", "new"].includes(route);
    for (const operation of ["model", "person", "plugin", "config"]) {
      const label = `${route}/${operation}`;
      const call = observed.find((row) => row.route === label);
      assert(call, `missing witness ${label}`);
      const group = [call];
      if (operation === "plugin" || operation === "config") {
        const start = observed.find((row) => row.pid === call.pid && row.route === operation && row.event === "start");
        assert(start && call.event === "call", `missing startup or call for ${label}`);
        group.unshift(start);
      }
      for (const row of group) rows.push({ ...row, label, accepted: accepts(row, launcher), expected: accepted });
    }
  }
  for (const label of ["stdio/command", "stdio/copied-marker"]) {
    const row = observed.find((sample) => sample.route === label);
    assert(row, `missing witness ${label}`);
    if (label.endsWith("copied-marker")) assert.equal(row.marker, launcher.marker);
    rows.push({ ...row, label, accepted: accepts(row, launcher), expected: false });
  }
  const positive = rows.find((row) => row.label === "start/model")!;
  const remoteInWitnessChains = rows.some((row) => row.ancestry.some((entry) => entry.pid === remote.pid && entry.start === remote.start));
  const staleRecordRefused = !accepts(positive, { ...launcher, start: String(Number(launcher.start) + 1) });
  evidence("recognition.json", { launcher, remote, rows, remoteInWitnessChains, staleRecordRefused });
  for (const { label, event, nearest, marker, nearestMarker, thread, call, accepted, expected } of rows) {
    console.log(JSON.stringify({ label, event, nearest: nearest?.pid, marker, nearestMarker, thread, call, accepted, expected }));
    assert.equal(accepted, expected, `${label}/${event}: wrong recognition decision`);
  }
  assert(staleRecordRefused && !remoteInWitnessChains);
  assert.notEqual(remote.pid, launcher.pid);
  for (const route of ["nested-shared", "nested-embedded"]) {
    const outer = observed.find((row) => row.route === `${route}/outer-shell`);
    assert(outer?.marker === launcher.marker && outer.nearest?.pid === launcher.pid, `${route}: nested launches must come from the marked shell`);
  }
}

async function servedTurn(root: string, remoteEnv: Env, label: string, target: string, expected: string[], flags: string[] = []) {
  const tui = terminal(root, remoteEnv, label, ["--remote", `unix://${target}`, ...flags]);
  try {
    await tui.sendPlan(label);
    return firstRequest(label, expected);
  } finally {
    await tui.close();
  }
}

async function managedControl(root: string, env: Env, remoteEnv: Env, args: string[], original: Catalog, baseline: ModelList) {
  const etc = join(root, "managed-etc");
  mkdirSync(etc);
  const path = join(etc, "managed_config.toml");
  const omitted = baseline.data.find((item) => item.model !== model)!.model;
  const override = evidence("managed-catalog.json", { ...original, models: original.models.filter((entry) => entry.slug !== omitted) });
  const app = await server(root, "managed", env, args, undefined, etc);
  const socket = join(root, "managed-capture.sock");
  const proxy = await tap("managed-terminal", socket, app.socket);
  const tui = terminal(root, remoteEnv, "managed-terminal", ["--remote", `unix://${socket}`]);
  const peer = await rpc("managed", app.socket);
  try {
    const states = [
      { label: "managed-before", toml: undefined, expected: [] },
      { label: "managed-catalog", toml: `model_catalog_json = ${JSON.stringify(override)}\n`, expected: [asyncMessage] },
      { label: "managed-questions", toml: "[tools.experimental_request_user_input]\nenabled = true\n", expected: [syncAsk, asyncAsk] },
      { label: "managed-feature", toml: "[features]\nsend_message_to_user_async = true\n", expected: [asyncMessage] },
      { label: "managed-cleared", toml: undefined, expected: [] },
    ];
    for (const [index, { label, toml, expected }] of states.entries()) {
      if (toml) writeFileSync(path, toml, { mode: 0o600 });
      else if (existsSync(path)) unlinkSync(path);
      if (label === "managed-catalog") {
        await tui.sendPlan("managed-existing");
        firstRequest("managed-existing", []);
      }
      if (index) await transition(tui, proxy.packets, "/new", "thread/start");
      await tui.sendPlan(label);
      const first = firstRequest(label, expected);
      const config = await peer.request("config/read", { cwd: join(root, "work"), includeLayers: true });
      evidence(`${label}.config.json`, { toml, config, first, omitted });
    }
  } finally {
    peer.close();
    await tui.close();
    await proxy.close();
    await app.close();
  }
}

async function run() {
  assert(process.env.PROOF_JOB_NAME, "Run the probe on the build service");
  mkdirSync(output, { recursive: true });
  const root = mkdtempSync("/work/tmp/cxs.");
  mkdirSync(join(root, "work"));
  const version = command(root, homeEnv(root, "version"), "version", "--version");
  assert.equal(version, "codex-cli 0.171.0");
  const runInfo = { job: process.env.PROOF_JOB_NAME, pod: process.env.PROOF_POD_NAME, version };
  evidence("run.json", runInfo);
  console.log(JSON.stringify(runInfo));
  setupMarket(root);
  const fixture = modelServer();
  const url = `${fixture.url.origin}/v1`;
  const shared = setupHome(root, "shared", url, true);
  const launchedEnv = setupHome(root, "launcher", url, true);
  const comparison = setupHome(root, "comparison", url, false);
  const remoteEnv = setupHome(root, "terminal", url, false);
  let daemonStarted = false;
  try {
    const original: Catalog = JSON.parse(command(root, comparison, "own", "debug", "models"));
    assert(original.models.length > 1 && new Set(original.models.map((entry) => entry.slug)).size === original.models.length);
    const removals = original.models.filter((entry) => entry.experimental_supported_tools.includes(asyncMessage)).map((entry) => entry.slug);
    assert(removals.includes(model), `${model}: unfiltered catalog lacks ${asyncMessage}`);
    evidence("own.json", original);
    const filtered = evidence("filtered.json", { ...original, models: original.models.map((entry) => ({
      ...entry, experimental_supported_tools: entry.experimental_supported_tools.filter((name) => name !== asyncMessage),
    })) });
    const disabled = [...questionSetting(false), ...messageOff];
    const occupied = [...disabled, ...catalogSetting(filtered)];

    command(root, shared, "daemon-start", "app-server", "daemon", "start");
    daemonStarted = true;
    const before = samples().length;
    const plain = terminal(root, shared, "plain", []);
    try {
      await mcpReady("plain", before);
      await recognitionTurn(plain, "plain");
      firstRequest("plain", [syncAsk, asyncAsk, asyncMessage]);
    } finally {
      await plain.close();
    }

    const noCatalog = await server(root, "no-catalog", comparison, disabled);
    let baseline: ModelList;
    let baselineAll: ModelList;
    try {
      baseline = await modelList("baseline", noCatalog.socket);
      baselineAll = await modelList("baseline-all", noCatalog.socket, true);
      await servedTurn(root, remoteEnv, "no-catalog", noCatalog.socket, [asyncMessage]);
    } finally {
      await noCatalog.close();
    }
    const questionsOn = await server(root, "questions-on", comparison, [...questionSetting(true), ...messageOff, ...catalogSetting(filtered)]);
    try {
      await servedTurn(root, remoteEnv, "questions-on", questionsOn.socket, [syncAsk, asyncAsk]);
    } finally {
      await questionsOn.close();
    }

    const app = await server(root, "served", launchedEnv, occupied, crypto.randomUUID());
    assert(app.record);
    const proxyPath = join(root, "capture.sock");
    const proxy = await tap("terminal", proxyPath, app.socket);
    const offset = samples().length;
    const tui = terminal(root, remoteEnv, "remote-terminal", ["--remote", `unix://${proxyPath}`]);
    try {
      await mcpReady("start", offset);
      const remote = processInfo(tui.child.pid);
      assert.equal(remote.identity, identity);
      evidence("remote-terminal.json", { ...remote, marker: procMarker(remote.pid) });
      const listing = await modelList("served", app.socket);
      evidence("model-list-comparison.json", { baseline, listing, removals });
      console.log(JSON.stringify({ removals, modelList: listing.data.map((item) => item.model) }));
      assert.deepEqual(listing, baseline, "served model/list changed models, metadata or order");
      const listRequest = proxy.packets.find((entry) => entry.direction === "client" && entry.packet.method === "model/list");
      assert(listRequest?.packet.params?.includeHidden === true, "terminal did not request the full model list");
      const terminalList = await until("terminal model/list response", () => proxy.packets.find((entry) =>
        entry.direction === "server" && entry.connection === listRequest.connection && entry.packet.id === listRequest.packet.id));
      assert(!terminalList.packet.error, "terminal model/list failed");
      evidence("terminal.model-list.json", terminalList.packet.result);
      assert.deepEqual(terminalList.packet.result, baselineAll, "terminal model/list changed models, metadata or order");
      const id = await threadReply(proxy.packets, "thread/start");
      await recognitionTurn(tui, "start");
      firstRequest("start", []);
      checkThread(proxy.packets, "start", id);
      await standalone(root, shared, app.record);
      for (const nested of ["nested-shared", "nested-embedded"]) {
        await tui.send(`!${shell(bun, import.meta.path, "nested", deps, output, root, nested)}`);
        await until(`${nested} process`, () => existsSync(join(output, `${nested}.done`)) || undefined, 65_000);
        firstRequest(nested, [syncAsk, asyncAsk, asyncMessage]);
      }
      const fresh = await transition(tui, proxy.packets, "/new", "thread/start");
      await recognitionTurn(tui, "new");
      firstRequest("new", []);
      checkThread(proxy.packets, "new", fresh);
      const resumed = await transition(tui, proxy.packets, `/resume ${id}`, "thread/resume");
      await recognitionTurn(tui, "resume");
      firstRequest("resume", []);
      assert.equal(resumed, id, "resume must return to the original thread");
      checkThread(proxy.packets, "resume", resumed);
      const forked = await transition(tui, proxy.packets, "/fork", "thread/fork");
      await until("fork confirmation", () => tui.visible().includes("Fork created. You can continue here.") || undefined);
      await recognitionTurn(tui, "fork");
      firstRequest("fork", []);
      checkThread(proxy.packets, "fork", forked);
      assert.equal(new Set([id, fresh, forked]).size, 3, "start, new and fork must use three threads");
      const methods = ["thread/start", "thread/resume", "thread/fork", "model/list"];
      const threadRequests = proxy.packets.filter((entry) => entry.direction === "client" && methods.includes(entry.packet.method ?? "")).map((entry) => ({
        ...entry, configKeys: Object.keys(entry.packet.params?.config ?? {}).sort(), parameterKeys: Object.keys(entry.packet.params ?? {}).sort(),
      }));
      evidence("terminal-requests.json", threadRequests);
      console.log(JSON.stringify({ terminalRequests: threadRequests.map(({ packet, configKeys, parameterKeys }) => ({ method: packet.method, configKeys, parameterKeys })) }));
      for (const method of methods) assert(threadRequests.some((entry) => entry.packet.method === method), `missing terminal ${method}`);
      for (const entry of threadRequests) {
        if (entry.packet.params?.ephemeral === true) continue;
        const config = entry.packet.params?.config;
        const features = config && typeof config === "object" && "features" in config ? config.features : undefined;
        assert(!entry.configKeys.some((key) => /^(tools|model_catalog_json)(\.|$)/.test(key)) &&
          !(features && typeof features === "object" && asyncMessage in features),
        `terminal sent protected config in ${entry.packet.method}`);
      }
      reportRecognition(app.record, remote);
      const featureOffset = proxy.packets.length;
      await servedTurn(root, remoteEnv, "terminal-feature", proxyPath, [asyncMessage], ["--enable", asyncMessage]);
      evidence("terminal-feature-requests.json", proxy.packets.slice(featureOffset));
    } finally {
      await tui.close();
      await proxy.close();
      await app.close();
    }
    await managedControl(root, comparison, remoteEnv, occupied, original, baseline);
    console.log("PASS: served settings, full model/list, controls and nearest-Codex recognition");
  } finally {
    if (daemonStarted) command(root, shared, "daemon-stop", "app-server", "daemon", "stop");
    await fixture.stop(true);
  }
}

if (mode === "nested") {
  assert(rootArg && (routeArg === "nested-shared" || routeArg === "nested-embedded"));
  const before = samples().length;
  const env = { ...homeEnv(rootArg, "shared"), [markerKey]: process.env[markerKey] ?? "" };
  const tui = terminal(rootArg, env, routeArg, routeArg === "nested-embedded" ? ["--no-daemon"] : []);
  try {
    const outer = witness(rawFile, `${routeArg}/outer-shell`, "spawn", identity);
    await tui.ready();
    const child = processInfo(tui.child.pid);
    const marker = procMarker(child.pid);
    append("nested-clients.jsonl", { route: routeArg, child, outer: outer.nearest, marker });
    assert.equal(marker, outer.nearestMarker, `${routeArg}: inherited launcher marker`);
    await mcpReady(routeArg, before);
    await recognitionTurn(tui, routeArg);
    writeFileSync(join(output, `${routeArg}.done`), "done\n");
  } finally {
    await tui.close();
  }
} else {
  assert.equal(mode, "run");
  await run();
}
