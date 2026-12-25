import assert from "node:assert/strict";
import { Database } from "bun:sqlite";
import { appendFileSync, existsSync, mkdirSync, readFileSync, readdirSync, realpathSync, statSync, unlinkSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { dirname, join, resolve } from "node:path";
import { managedFiles, watchManagedFiles } from "./codex-mech-watch";
import { markerKey, processInfo, procMarker } from "./codex-served-witness";
import { wire, type Capture } from "./codex-served-wire";

const [scratchArg, outputArg] = process.argv.slice(2);
assert(process.env.PROOF_JOB_NAME && scratchArg && outputArg, "Run codex-mech.sh on the build service");
const scratch = resolve(scratchArg);
const output = resolve(outputArg);
const cwd = join(scratch, "work");
mkdirSync(cwd);
mkdirSync(join(scratch, "tmp"));
mkdirSync(output, { recursive: true });
const binary = realpathSync(join(scratch, "node_modules/@openai/codex-linux-x64/vendor/x86_64-unknown-linux-musl/bin/codex"));
const binaryMetadata = statSync(binary, { bigint: true });
const identity = `${binaryMetadata.dev}:${binaryMetadata.ino}`;
const { Terminal: Screen } = createRequire(join(scratch, "package.json"))("@xterm/headless");
const { tap, rpc } = wire(scratch, output);
const model = "gpt-6.2-sol";
const asyncMessage = "send_message_to_user_async";
const questions = ["request_user_input", "request_user_input_async"];
const nativeTools = [...questions, asyncMessage];
const queueCadenceMs = 10_000;
const now = () => process.hrtime.bigint().toString();

type Env = Record<string, string>;
type Tool = { name?: string; type: string; tools?: Tool[] };
type Input = { type: string; role?: string; content?: unknown; tools?: Tool[] };
type ModelRequest = { number: number; route?: string; input: Input[]; tools: Tool[]; offered: string[]; at: string };
type QueuedRow = { id: string; payload_json: string };
type Terminal = {
  child: Pick<Bun.Subprocess, "exitCode">;
  ready(): Promise<void>;
  send(text: string): Promise<void>;
  visible(): string;
  finished(route: string): Promise<void>;
  close(): Promise<void>;
};

function save(name: string, value: unknown) {
  const file = join(output, `${name}.json`);
  writeFileSync(file, JSON.stringify(value, null, 2) + "\n");
  return file;
}

function record(name: string, value: unknown) {
  appendFileSync(join(output, `${name}.jsonl`), JSON.stringify(value) + "\n");
}

async function until<T>(label: string, sample: () => T | undefined | Promise<T | undefined>, timeout = 25_000): Promise<T> {
  const deadline = performance.now() + timeout;
  for (;;) {
    const value = await sample();
    if (value !== undefined) return value;
    if (performance.now() >= deadline) throw new Error(`Timed out waiting for ${label}`);
    await Bun.sleep(75);
  }
}

function setupHome(name: string, modelUrl: string): Env {
  const home = join(scratch, name);
  const codexHome = join(home, "c");
  mkdirSync(join(codexHome, "app-server-daemon"), { recursive: true });
  writeFileSync(join(codexHome, "app-server-daemon/settings.json"), '{"updater":{"autoUpdateEnabled":false}}\n');
  writeFileSync(join(codexHome, "config.toml"), [
    `model = ${JSON.stringify(model)}`, 'model_provider = "standin"', 'approval_policy = "never"',
    'sandbox_mode = "danger-full-access"', 'check_for_update_on_startup = false', 'thread_unload_delay_secs = 1',
    '[analytics]', 'enabled = false', '[model_providers.standin]', 'name = "standin"',
    `base_url = ${JSON.stringify(modelUrl)}`, 'wire_api = "responses"',
    'experimental_bearer_token = "synthetic-local-only"', 'requires_openai_auth = false',
    `[projects.${JSON.stringify(cwd)}]`, 'trust_level = "trusted"', '',
  ].join("\n"));
  return { HOME: home, CODEX_HOME: codexHome, PATH: `${dirname(binary)}:/usr/bin:/bin`, TERM: "xterm-256color", LANG: "C.UTF-8", SHELL: "/bin/bash", TMPDIR: join(scratch, "tmp") };
}

function launch(label: string, env: Env, argv: string[], terminal?: Bun.Terminal) {
  const beforeSpawn = now();
  const child = terminal
    ? Bun.spawn(argv, { cwd, env, terminal })
    : Bun.spawn(argv, { cwd, env, stdin: "ignore", stdout: Bun.file(join(output, `${label}.out`)), stderr: Bun.file(join(output, `${label}.err`)) });
  record("launches", { label, argv, pid: child.pid, beforeSpawn, afterSpawn: now(), codexHome: env.CODEX_HOME });
  return child;
}

async function command(label: string, env: Env, ...args: string[]) {
  const child = launch(label, env, [binary, ...args]);
  const timer = setTimeout(() => child.kill("SIGKILL"), 25_000);
  let status: number;
  try {
    status = await child.exited;
  } finally {
    clearTimeout(timer);
  }
  const stdout = readFileSync(join(output, `${label}.out`), "utf8").trim();
  const stderr = readFileSync(join(output, `${label}.err`), "utf8").trim();
  assert.equal(status, 0, `${label}: ${stderr}\n${stdout}`);
  return stdout;
}

const requests: ModelRequest[] = [];
const heldTurn = Promise.withResolvers<void>();
const fixture = Bun.serve({ hostname: "127.0.0.1", port: 0, async fetch(request) {
  if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/responses") {
    return new Response("Only Responses POST is supported", { status: 404 });
  }
  const body = await request.json();
  const input: Input[] = body.input ?? [];
  const title = body.text?.format?.type === "json_schema";
  const latest = JSON.stringify(input.findLast((entry) => entry.role === "user")?.content) ?? "";
  const route = title ? undefined : /\bMechanism ([a-z-]+)\b/.exec(latest)?.[1];
  const tools: Tool[] = [...(body.tools ?? []), ...input.filter((item) => item.type === "additional_tools").flatMap((item) => item.tools ?? [])];
  const offered = tools.flatMap((tool) => tool.tools ? tool.tools.map((entry) => entry.name ?? entry.type) : [tool.name ?? tool.type]);
  const entry = { number: requests.length + 1, route, at: now(), input, tools, offered, model: body.model, title };
  requests.push(entry);
  record("model-requests", entry);
  if (route === "queue-hold") await heldTurn.promise;
  const id = `resp_${entry.number}`;
  const item = { type: "message", role: "assistant", id: `msg_${entry.number}`, status: "completed", phase: "final_answer",
    content: [{ type: "output_text", annotations: [], text: title ? '{"title":"Codex mechanism"}' : `Finished ${route ?? "setup"}.` }] };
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

function terminal(label: string, env: Env, args: string[]): Terminal {
  const dims = { cols: 140, rows: 42 };
  const screen = new Screen({ ...dims, allowProposedApi: true });
  let activity = "";
  screen.parser.registerOscHandler(7501, (data: string) => {
    activity = /^state=([^:]+):app=codex$/.exec(data)?.[1] ?? activity;
    return false;
  });
  const decoder = new TextDecoder();
  const tty = new Bun.Terminal({ ...dims, data(_terminal, bytes) {
    const chunk = decoder.decode(bytes, { stream: true });
    appendFileSync(join(output, `${label}.terminal.log`), chunk);
    screen.write(chunk);
  } });
  screen.onData((data: string) => tty.write(data));
  const child = launch(label, env, [binary, "--no-alt-screen", ...args], tty);
  function visible() {
    const buffer = screen.buffer.active;
    return Array.from({ length: dims.rows }, (_, row) => buffer.getLine(buffer.baseY + row)?.translateToString(true) ?? "").join("\n");
  }
  async function ready() {
    await until(`${label} composer`, () => {
      assert.equal(child.exitCode, null, `${label} exited: ${visible()}`);
      const buffer = screen.buffer.active;
      const cursor = buffer.getLine(buffer.baseY + buffer.cursorY)?.translateToString(true) ?? "";
      if ((activity === "idle" || activity === "done") && screen.modes.bracketedPasteMode &&
          /(?:^|│)\s*›(?:\s*Ask Codex.*)?\s*$/.test(cursor) && visible().toLowerCase().includes(model) && !/model:\s*loading/.test(visible())) return true;
    });
  }
  async function send(text: string) {
    await ready();
    record(`${label}.input`, { text });
    tty.write(`\x1b[200~${text}\x1b[201~\r`);
  }
  async function finished(route: string) {
    await until(`${label} finished ${route}`, () => {
      assert.equal(child.exitCode, null, `${label} exited: ${visible()}`);
      if (visible().includes(`Finished ${route}.`)) return true;
    });
    await ready();
  }
  async function close() {
    writeFileSync(join(output, `${label}.screen.txt`), visible());
    if (child.exitCode === null && child.signalCode === null) child.kill();
    await child.exited;
    tty.close();
    screen.dispose();
  }
  return { child, ready, send, visible, finished, close };
}

const remote = (socket: string) => ["--remote", `unix://${socket}`];

async function appServer(label: string, env: Env, args: string[], overlay?: string) {
  const socket = join(scratch, `${label}.sock`);
  const marker = crypto.randomUUID();
  const appArgv = [binary, "app-server", "--listen", `unix://${socket}`, ...args];
  const proot = join(scratch, "proot/usr/bin/proot");
  const argv = overlay ? [proot, "-b", `${overlay}:/etc/codex`, ...appArgv] : appArgv;
  const child = launch(label, { ...env, [markerKey]: marker, ...(overlay ? { LD_LIBRARY_PATH: join(scratch, "proot/usr/lib/x86_64-linux-gnu") } : {}) }, argv);
  async function close() {
    if (child.exitCode === null && child.signalCode === null) child.kill(overlay ? "SIGQUIT" : "SIGTERM");
    await child.exited;
  }
  try {
    await until(`${label} Unix socket`, () => {
      assert.equal(child.exitCode, null, `${label} exited`);
      return existsSync(socket) || undefined;
    });
    const pid = overlay ? Number(readFileSync(`/proc/${child.pid}/task/${child.pid}/children`, "utf8").trim().split(/\s+/)[0]) : child.pid;
    const process = processInfo(pid);
    const mappings = overlay ? readFileSync(`/proc/${pid}/maps`, "utf8").split("\n").filter((line) => line.endsWith(` ${binary}`)) : [];
    if (overlay) {
      assert(mappings.some((line) => line.split(/\s+/)[1] === "r-xp"), `PRoot tracee ${pid} does not map the Codex executable`);
    } else {
      assert.equal(process.identity, identity);
    }
    assert.equal(procMarker(pid), marker);
    save(`${label}.process`, { ...process, marker, wrapperPid: overlay ? child.pid : undefined, mappings });
    return { child, socket, close };
  } catch (error) {
    await close();
    throw error;
  }
}

async function threadReply(packets: Capture[], method: string, offset = 0) {
  return until(`${method} thread ID`, () => {
    const request = packets.slice(offset).find((entry) => entry.direction === "client" && entry.packet.method === method && entry.packet.params?.ephemeral !== true);
    if (!request) return;
    const reply = packets.slice(offset).find((entry) => entry.direction === "server" && !entry.packet.method && entry.connection === request.connection && entry.packet.id === request.packet.id);
    if (!reply) return;
    assert(!reply.packet.error, `${method}: ${JSON.stringify(reply.packet.error)}`);
    const result = reply.packet.result as { thread: { id: string } };
    assert(result?.thread?.id);
    return result.thread.id;
  });
}

function onThread(packets: Capture[], route: string, id: string) {
  const turn = packets.find((entry) => entry.direction === "client" && entry.packet.method === "turn/start" &&
    JSON.stringify(entry.packet.params?.input ?? []).includes(`Mechanism ${route}`));
  assert.equal(turn?.packet.params?.threadId, id, `${route} targeted the wrong thread`);
}

async function turn(tui: Terminal, route: string, plan = false) {
  await tui.send(`${plan ? "/plan " : ""}Mechanism ${route}`);
  await tui.finished(route);
  const request = requests.find((row) => row.route === route);
  assert(request?.offered.length, `${route}: absent or empty model tool inventory`);
  return request;
}

async function managedControl(env: Env, args: string[]) {
  const overlay = join(scratch, "managed-etc");
  mkdirSync(overlay);
  const watcher = watchManagedFiles(overlay);
  const managedFile = join(overlay, "managed_config.toml");
  const toml = "[tools.experimental_request_user_input]\nenabled = true\n";
  function admission(step: string) {
    const result = { step, at: now(), filesPresent: managedFiles.filter((file) => existsSync(join(overlay, file))), ...watcher.check() };
    record("watcher", result);
    console.log(JSON.stringify(result));
    return result;
  }
  function expectTools(route: string, request: ModelRequest, id: string, expected: string[]) {
    const seen = request.offered.filter((tool) => nativeTools.includes(tool));
    const result = { route, id, modelRequest: request.number, seen };
    record("managed-tools", result);
    console.log(JSON.stringify(result));
    assert.deepEqual(seen.toSorted(), expected.toSorted());
  }
  try {
    save("watcher-start", { directory: overlay, files: managedFiles, armedBefore: watcher.armedAt, appLaunchFollows: now() });
    const app = await appServer("managed", env, args, overlay);
    const proxy = await tap("managed-terminal", join(scratch, "managed-tap.sock"), app.socket);
    const peer = await rpc("managed-observer", app.socket);
    const tui = terminal("managed-terminal", env, remote(join(scratch, "managed-tap.sock")));
    try {
      const before = await threadReply(proxy.packets, "thread/start");
      const baseline = await turn(tui, "managed-baseline", true);
      onThread(proxy.packets, "managed-baseline", before);
      expectTools("before change", baseline, before, []);
      const clean = admission("before transient writes");
      assert(clean.allowed && clean.filesPresent.length === 0 && clean.events.length === 0);
      for (const name of managedFiles) {
        const path = join(overlay, name);
        writeFileSync(path, "# transient\n");
        unlinkSync(path);
      }
      const transient = admission("after create and delete between checks");
      assert(!transient.allowed && transient.filesPresent.length === 0);
      for (const name of managedFiles) {
        for (const event of ["CREATE", "CLOSE_WRITE", "DELETE"]) {
          assert(transient.events.some((entry) => entry.name === name && entry.kinds.includes(event)), `${name}: watcher missed ${event}`);
        }
      }
      writeFileSync(managedFile, toml);
      const added = admission("after enabling questions");
      assert(!added.allowed && added.filesPresent.includes("managed_config.toml") && added.events.some((event) => event.kinds.includes("CREATE")));
      const offset = proxy.packets.length;
      await tui.send("/new");
      const affected = await threadReply(proxy.packets, "thread/start", offset);
      assert.notEqual(affected, before);
      const enabled = await turn(tui, "managed-enabled", true);
      onThread(proxy.packets, "managed-enabled", affected);
      expectTools("loaded with managed config", enabled, affected, questions);
      const loadedConfig = await peer.request("config/read", { cwd, includeLayers: true });
      save("managed-present-config", loadedConfig);
      assert(JSON.stringify(loadedConfig).includes("/etc/codex/managed_config.toml"));
      unlinkSync(managedFile);
      const cleared = admission("after clearing managed config");
      assert(!cleared.allowed && cleared.filesPresent.length === 0 && cleared.events.some((event) => event.kinds.includes("DELETE")));
      const cleanConfig = await peer.request("config/read", { cwd, includeLayers: true });
      save("managed-cleared-config", cleanConfig);
      assert(!JSON.stringify(cleanConfig).includes("/etc/codex/managed_config.toml"));
      const retained = await turn(tui, "managed-retained", true);
      onThread(proxy.packets, "managed-retained", affected);
      expectTools("same loaded thread after clear", retained, affected, questions);
      const freshOffset = proxy.packets.length;
      await tui.send("/new");
      const fresh = await threadReply(proxy.packets, "thread/start", freshOffset);
      assert.notEqual(fresh, affected);
      const freshTurn = await turn(tui, "managed-fresh", true);
      onThread(proxy.packets, "managed-fresh", fresh);
      expectTools("fresh thread after clear", freshTurn, fresh, []);
      const after = admission("later check with no events and no managed files");
      assert(!after.allowed && after.events.length === 0 && after.filesPresent.length === 0);
    } finally {
      await tui.close();
      peer.close();
      await proxy.close();
      await app.close();
    }
  } finally {
    watcher.close();
  }
}

function sqliteRows<T>(dir: string, file: string, query: string, thread: string): T[] {
  const path = join(dir, file);
  if (!existsSync(path)) return [];
  const db = new Database(path, { readonly: true });
  try {
    return db.query<T, [string]>(query).all(thread);
  } finally {
    db.close();
  }
}

function queued(dir: string, thread: string) {
  return sqliteRows<QueuedRow>(dir, "queue_1.sqlite", "SELECT id, payload_json FROM queued_items WHERE thread_id = ? ORDER BY queue_order", thread);
}

function snapshot(label: string, env: Env, privateHome: string, thread: string) {
  const read = (directory: string) => ({
    directory, files: readdirSync(directory).filter((file) => file.endsWith(".sqlite")).sort(),
    queue: queued(directory, thread),
    threadRows: sqliteRows(directory, "state_5.sqlite", "SELECT id, rollout_path FROM threads WHERE id = ?", thread),
  });
  const result = { label, thread, at: now(), private: read(privateHome), default: read(env.CODEX_HOME) };
  record("sqlite", result);
  console.log(JSON.stringify(result));
  return result;
}

async function queueMessage(env: Env, label: string, thread: string, flags: string[]) {
  const receipt = await command(label, env, ...flags, "queue", "--thread", thread, `--message=Mechanism ${label}`);
  const pattern = /^Queued message ([0-9a-f-]+) for thread ([0-9a-f-]+)\.$/;
  const match = pattern.exec(receipt);
  assert(match && match[2] === thread, `${label}: missing queue receipt for ${thread}: ${receipt}`);
  record("queue-commands", { label, thread, id: match[1], receipt });
  return match[1];
}

function assertQueued(rows: QueuedRow[], id: string, route: string) {
  assert(rows.some((row) => row.id === id && row.payload_json.includes(`Mechanism ${route}`)), `Missing queued row ${id} for ${route}`);
}

function rollout(env: Env, thread: string) {
  const sessions = join(env.CODEX_HOME, "sessions");
  const paths = existsSync(sessions) ? readdirSync(sessions, { recursive: true, encoding: "utf8" }) : [];
  const matches = paths.filter((path) => path.endsWith(`-${thread}.jsonl`));
  assert(matches.length <= 1, `More than one rollout for ${thread}`);
  return matches[0] ? join(sessions, matches[0]) : undefined;
}

async function plainResume(env: Env, thread: string, route: string, absent: string, defaultControl?: string) {
  const offset = requests.length;
  const startedAt = performance.now();
  const lockPath = join(env.CODEX_HOME, "thread-writer-locks", `${thread}.lock`);
  const flock = ["flock", "--shared", "--conflict-exit-code", "42"];
  const tui = terminal(route, env, ["resume", thread]);
  try {
    await tui.ready();
    if (defaultControl) await tui.finished(defaultControl);
    const request = await turn(tui, route);
    assert(JSON.stringify(request.input).includes("Mechanism queue-seed"), `${route} did not include the served transcript`);
    const path = rollout(env, thread);
    assert(path, `No rollout found by exact ID ${thread}`);
    await until(`${route} on exact-ID rollout`, () => readFileSync(path, "utf8").includes(`Mechanism ${route}`) || undefined);
    await Bun.sleep(queueCadenceMs + 2_000);
    assert.equal(tui.child.exitCode, null, `${route} exited before the observation completed`);
    assert(existsSync(lockPath), `${route}: plain resume did not create the thread's writer lock`);
    const held = Bun.spawnSync([...flock, "--nonblock", lockPath, "/bin/true"], { env, timeout: 2_000 });
    assert.equal(held.exitCode, 42, `${route}: writer lock was not held: ${held.stderr.toString()}`);
    record("writer-locks", { route, thread, path: lockPath, heldExit: held.exitCode, at: now() });
    const observed = requests.slice(offset);
    const leaked = observed.some((row) => JSON.stringify(row.input).includes(`Mechanism ${absent}`));
    assert(!leaked && !tui.visible().includes(`Mechanism ${absent}`), `${route}: plain resume received ${absent}`);
    const control = defaultControl ? observed.find((row) => row.route === defaultControl)?.number : undefined;
    if (defaultControl) assert(control, "The plain-resume default queue control did not reach the model");
    const elapsedMs = Math.round(performance.now() - startedAt);
    record("plain-resumes", { route, thread, path, modelRequest: request.number, control, absent, elapsedMs });
    console.log(JSON.stringify({ route, thread, path, modelRequest: request.number, control, absent, elapsedMs }));
  } finally {
    await tui.close();
  }
  const release = launch(`${route}-writer-release`, env, [...flock, "--timeout", "20", lockPath, "/bin/true"]);
  const exitCode = await release.exited;
  assert.equal(exitCode, 0, `${route}: the plain runtime did not release the thread's writer lock`);
  record("writer-locks", { route, thread, path: lockPath, releasedExit: exitCode, at: now() });
  console.log(JSON.stringify({ route, thread, writerReleased: true }));
}

async function controlThread(env: Env) {
  const app = await appServer("default-control", env, []);
  const socket = join(scratch, "default-tap.sock");
  const proxy = await tap("default-terminal", socket, app.socket);
  const tui = terminal("default-terminal", env, remote(socket));
  const peer = await rpc("default-observer", app.socket);
  try {
    const id = await threadReply(proxy.packets, "thread/start");
    await turn(tui, "default-seed");
    await peer.request("thread/name/set", { threadId: id, name: "Default queue control" });
    return id;
  } finally {
    peer.close();
    await tui.close();
    await proxy.close();
    await app.close();
  }
}

async function queueControl(env: Env, protectedArgs: string[]) {
  const controlThreadId = await controlThread(env);
  const privateHome = join(scratch, "sqlite-private");
  mkdirSync(privateHome, { mode: 0o700 });
  const sqlite = ["-c", `sqlite_home=${JSON.stringify(privateHome)}`];
  const app = await appServer("private", env, [...protectedArgs, ...sqlite]);
  const socket = join(scratch, "private-tap.sock");
  const proxy = await tap("private-terminal", socket, app.socket);
  const peer = await rpc("private-observer", app.socket);
  const tui = terminal("private-terminal", env, remote(socket));
  try {
    const thread = await threadReply(proxy.packets, "thread/start");
    assert.notEqual(thread, controlThreadId);
    try {
      await turn(tui, "queue-seed");
      onThread(proxy.packets, "queue-seed", thread);
      await peer.request("thread/name/set", { threadId: thread, name: "Served private queue" });
      const initial = snapshot("before queue", env, privateHome, thread);
      assert.equal(initial.private.threadRows.length, 1);
      assert.equal(initial.default.threadRows.length, 0);
      assert.equal(initial.private.queue.length, 0);
      const id = await queueMessage(env, "queue-loaded", thread, sqlite);
      await tui.finished("queue-loaded");
      const taken = requests.find((row) => row.route === "queue-loaded");
      assert(taken && JSON.stringify(taken.input).includes("Mechanism queue-seed"));
      assert(!snapshot("served received a", env, privateHome, thread).private.queue.some((row) => row.id === id));
      console.log(JSON.stringify({ case: "a", thread, submission: id, modelRequest: taken.number }));
    } finally {
      await tui.close();
    }
    const unloaded = await until("served thread unloaded", async () => {
      const result = await peer.request("thread/read", { threadId: thread, includeTurns: false }) as { thread: { status: { type: string } } };
      if (result.thread.status.type === "notLoaded") return result;
    });
    save("private-unloaded", unloaded);
    const waiting = await queueMessage(env, "queue-unloaded", thread, sqlite);
    assertQueued(snapshot("b before plain resume", env, privateHome, thread).private.queue, waiting, "queue-unloaded");

    const picker = terminal("plain-picker", env, ["resume"]);
    try {
      await until("plain picker lists its known default entry", () => {
        assert.equal(picker.child.exitCode, null, picker.visible());
        if (picker.visible().includes("Resume a previous session") && picker.visible().includes("Default queue control")) return true;
      });
      const listed = picker.visible().includes("Served private queue");
      const pickerResult = { case: "c picker", thread, defaultControl: controlThreadId, listed };
      save("plain-picker", pickerResult);
      console.log(JSON.stringify(pickerResult));
    } finally {
      await picker.close();
    }

    const unindexed = snapshot("c before exact-ID resume", env, privateHome, thread);
    assert.equal(unindexed.default.threadRows.length, 0);
    assertQueued(unindexed.private.queue, waiting, "queue-unloaded");
    await plainResume(env, thread, "plain-exact-unindexed", "queue-unloaded");
    assertQueued(snapshot("c after exact-ID resume", env, privateHome, thread).private.queue, waiting, "queue-unloaded");

    const defaultControl = await queueMessage(env, "queue-default-control", thread, []);
    const beforePlain = snapshot("b default control and private row both pending", env, privateHome, thread);
    assertQueued(beforePlain.default.queue, defaultControl, "queue-default-control");
    assertQueued(beforePlain.private.queue, waiting, "queue-unloaded");
    await plainResume(env, thread, "plain-after-unload", "queue-unloaded", "queue-default-control");
    const afterPlain = snapshot("b after plain resume", env, privateHome, thread);
    assert(!afterPlain.default.queue.some((row) => row.id === defaultControl));
    assertQueued(afterPlain.private.queue, waiting, "queue-unloaded");

    const offset = proxy.packets.length;
    const resumed = terminal("private-resumed", env, [...remote(socket), "resume", thread]);
    try {
      assert.equal(await threadReply(proxy.packets, "thread/resume", offset), thread);
      await resumed.finished("queue-unloaded");
      const received = requests.find((row) => row.route === "queue-unloaded");
      assert(received, "Served resume did not send the private queued marker to the model");
      assert(!snapshot("served resumed and received b", env, privateHome, thread).private.queue.some((row) => row.id === waiting));
      console.log(JSON.stringify({ case: "served resumed", thread, submission: waiting, modelRequest: received.number }));
      await resumed.send("Mechanism queue-hold");
      await until("served thread in flight before crash", () => requests.find((row) => row.route === "queue-hold"));
      onThread(proxy.packets, "queue-hold", thread);
      const crashItem = await queueMessage(env, "queue-crash", thread, [...remote(socket), ...sqlite]);
      assertQueued(snapshot("e before SIGKILL", env, privateHome, thread).private.queue, crashItem, "queue-crash");
      app.child.kill("SIGKILL");
      await app.child.exited;
      assert.equal(app.child.signalCode, "SIGKILL");
      const crash = { thread, submission: crashItem, pid: app.child.pid, signal: app.child.signalCode, at: now() };
      save("crash", crash);
      console.log(JSON.stringify(crash));
      heldTurn.resolve();
      assertQueued(snapshot("e after SIGKILL", env, privateHome, thread).private.queue, crashItem, "queue-crash");
      await plainResume(env, thread, "plain-after-crash", "queue-crash");
      assertQueued(snapshot("e after plain resume", env, privateHome, thread).private.queue, crashItem, "queue-crash");
    } finally {
      await resumed.close();
    }
  } finally {
    peer.close();
    await proxy.close();
    await app.close();
  }
}

try {
  const url = `${fixture.url.origin}/v1`;
  const catalogEnv = setupHome("catalog", url);
  const version = await command("version", catalogEnv, "--version");
  assert.equal(version, "codex-cli 0.171.0");
  const run = { job: process.env.PROOF_JOB_NAME, pod: process.env.PROOF_POD_NAME, version };
  save("run", run);
  console.log(JSON.stringify(run));
  const catalog = JSON.parse(await command("catalog", catalogEnv, "debug", "models"));
  assert(catalog.models.some((entry: { slug: string; experimental_supported_tools: string[] }) => entry.slug === model && entry.experimental_supported_tools.includes(asyncMessage)));
  for (const entry of catalog.models) entry.experimental_supported_tools = entry.experimental_supported_tools.filter((tool: string) => tool !== asyncMessage);
  const protectedArgs = ["-c", "tools.experimental_request_user_input.enabled=false", "-c", "features.send_message_to_user_async=false",
    "-c", `model_catalog_json=${JSON.stringify(save("filtered-catalog", catalog))}`];
  const cases = [
    { name: "managed timing", execute: () => managedControl(setupHome("managed", url), protectedArgs) },
    { name: "private queue", execute: () => queueControl(setupHome("queue", url), protectedArgs) },
  ];
  let failures = 0;
  for (const { name, execute } of cases) {
    try {
      await execute();
      console.log(`PASS: ${name}`);
    } catch (error) {
      console.error(`FAIL: ${name}`, error);
      failures++;
    }
  }
  assert.equal(failures, 0, "One or more mechanisms failed");
} finally {
  heldTurn.resolve();
  await fixture.stop(true);
}
