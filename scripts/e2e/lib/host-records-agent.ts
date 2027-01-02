import {
  existsSync,
  lstatSync,
  mkdirSync,
  openSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { createConnection, createServer, type Socket } from "node:net";
import { dirname, join } from "node:path";

const launch = JSON.parse(process.env.HOST_RECORDS_LAUNCH_JSON ?? "null");
if (!launch || typeof launch.session !== "string")
  throw new Error("HOST_RECORDS_LAUNCH_JSON must name an actual Claude launch");
const {
  session,
  root,
  plugin,
  model,
  listener,
  nats,
  dispatch,
  agentToken,
  resume,
  pluginData,
  terminal,
  bun,
  claude,
  claudeVersion,
  legion,
  recordsFile,
} = launch;
const version = Bun.spawnSync([claude, "--version"], { env: process.env });
const printed = new TextDecoder().decode(version.stdout).trim();
if (version.exitCode !== 0 || printed !== `${claudeVersion} (Claude Code)`)
  throw new Error(`The actual Claude executable is ${printed}, not ${claudeVersion}`);
const memory = "/run/host-records";
/** How many links the file system reports for a socket in the directory. Claude Code takes only one. */
const socketLinks = async (directory: string): Promise<number> => {
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  const path = `${directory}/links.sock`;
  const server = createServer();
  await new Promise<void>((resolve, reject) => {
    server.once("error", reject);
    server.listen(path, resolve);
  });
  const { nlink } = lstatSync(path);
  await new Promise<void>((resolve) => server.close(() => resolve()));
  rmSync(path, { force: true });
  return nlink;
};
const sockets: Record<string, number> = {};
let runtimeDirectory = `${root}/runtime`;
if (existsSync(memory)) {
  for (const directory of [
    runtimeDirectory,
    `${memory}/session`,
    "/tmp/host-records",
    "/dev/shm/host-records",
  ])
    sockets[directory] = await socketLinks(directory);
  const single = Object.keys(sockets).find((directory) => sockets[directory] === 1);
  if (single === undefined)
    throw new Error(`No directory of this pod gives a socket one link: ${JSON.stringify(sockets)}`);
  runtimeDirectory = single;
}
for (const directory of [
  root,
  `${root}/cwd`,
  `${root}/home`,
  `${root}/config`,
  `${root}/tmp`,
  runtimeDirectory,
  `${root}/proof`,
])
  mkdirSync(directory, { recursive: true, mode: 0o700 });
for (const [name, content] of Object.entries<string>(launch.files)) {
  mkdirSync(dirname(join(root, name)), { recursive: true, mode: 0o700 });
  writeFileSync(join(root, name), content, { mode: 0o600 });
}
const config = `${root}/config`;
writeFileSync(
  `${config}/envoy.json`,
  JSON.stringify({
    envoy: { url: listener, natsUrls: [nats], ...launch.envoyFile },
    dispatch: { enabled: true, serverUrl: dispatch, token: agentToken },
  }),
  { mode: 0o600 }
);
writeFileSync(
  `${config}/settings.json`,
  JSON.stringify({ skipDangerousModePermissionPrompt: true, autoMemoryEnabled: false }),
  { mode: 0o600 }
);
const key = "host-records-scripted-model-no-credential";
const onboarding = JSON.stringify({
  hasCompletedOnboarding: true,
  numStartups: 3,
  projects: { [`${root}/cwd`]: { hasTrustDialogAccepted: true } },
  customApiKeyResponses: { approved: [key.slice(-20)], rejected: [] },
});
for (const file of [`${root}/home/.claude.json`, `${config}/.claude.json`])
  if (!existsSync(file)) writeFileSync(file, onboarding, { mode: 0o600 });
writeFileSync(
  `${config}/mcp.json`,
  JSON.stringify({
    mcpServers: {
      legion: {
        command: bun,
        args: [`${plugin}/dist/envoy-channel.js`],
        env: { CLAUDE_PLUGIN_DATA: `${config}/${pluginData}` },
      },
    },
  }),
  { mode: 0o600 }
);
const secondPlugin = `${root}/second-plugin`;
const pluginFolders = !existsSync(secondPlugin)
  ? [plugin]
  : existsSync(`${secondPlugin}/loads-first`)
    ? [secondPlugin, plugin]
    : [plugin, secondPlugin];
const argv = [
  claude,
  ...(terminal
    ? []
    : [
        "-p",
        "--input-format",
        "stream-json",
        "--output-format",
        "stream-json",
        "--verbose",
        "--replay-user-messages",
        "--thinking-display",
        "summarized",
      ]),
  "--permission-mode",
  "bypassPermissions",
  ...(launch.startsOwnServer === true ? ["--debug-file", `${root}/claude-debug.log`] : ["--strict-mcp-config", "--mcp-config", `${config}/mcp.json`]),
  ...(launch.marketplace === undefined ? pluginFolders.flatMap((folder) => ["--plugin-dir", folder]) : []),
  ...(launch.forkFrom
    ? ["--resume", launch.forkFrom, "--fork-session", "--session-id", session]
    : [resume ? "--resume" : "--session-id", session]),
  "--model",
  "claude-sonnet-4-6",
  "--append-system-prompt",
  "This is an isolated functional proof. Reply with HOST-RECORDS-MODEL-ACK. Use a named Envoy tool only when requested.",
];
const env: NodeJS.ProcessEnv = {
  ...process.env,
  HOME: `${root}/home`,
  TMPDIR: `${root}/tmp`,
  XDG_RUNTIME_DIR: runtimeDirectory,
  CLAUDE_CONFIG_DIR: config,
  CLAUDE_PROJECT_DIR: `${root}/cwd`,
  LEGION_HOST_RECORDS_PROOF_DIR: `${root}/proof`,
  HOST_RECORDS_RUN: launch.run,
  ANTHROPIC_BASE_URL: model,
  ANTHROPIC_API_KEY: key,
  DISABLE_AUTOUPDATER: "1",
  DISABLE_TELEMETRY: "1",
  DISABLE_ERROR_REPORTING: "1",
  DISABLE_NON_ESSENTIAL_MODEL_CALLS: "1",
  CLAUDE_CODE_DISABLE_CRON: "1",
  ENVOY_HEARTBEAT_MS: "1000",
  ...(terminal ? {} : { LEGION_ROLE: "implementer", LEGION_ISSUE: "HOST-RECORDS" }),
  ...launch.environment,
};
delete env.HOST_RECORDS_LAUNCH_JSON;
delete env.ENVOY_SESSION_ID;
if (env.HOST_RECORDS_ENVOY_SESSION_ID !== undefined) env.ENVOY_SESSION_ID = env.HOST_RECORDS_ENVOY_SESSION_ID;
delete env.CLAUDE_CODE_SESSION_ID;
if (launch.marketplace !== undefined && !resume) {
  for (const words of [["marketplace", "add", launch.marketplace.folder], ["install", launch.marketplace.plugin]]) {
    const ran = Bun.spawnSync([claude, "plugin", ...words], { cwd: `${root}/cwd`, env });
    if (ran.exitCode !== 0) throw new Error(`claude plugin ${words.join(" ")} failed: ${ran.stdout.toString()}${ran.stderr.toString()}`);
  }
  if (launch.marketplace.updatesItself === true) {
    const file = `${config}/plugins/known_marketplaces.json`;
    const known = JSON.parse(readFileSync(file, "utf8"));
    known[launch.marketplace.name].autoUpdate = true;
    writeFileSync(file, JSON.stringify(known), { mode: 0o600 });
  }
}
const raw = `${root}/${launch.isBeside ? "host-output-beside.log" : "host-output.log"}`;
const stderr = openSync(`${root}/host-stderr.log`, "a", 0o600);
let output = "";
const quote = (word: string) => `'${word.replaceAll("'", "'\\''")}'`;
const tmux = `${root}/${launch.isBeside ? "tmux-beside" : "tmux"}`;
if (terminal) {
  const launched = Bun.spawnSync(
    [
      "tmux",
      "-u",
      "-S",
      tmux,
      "-f",
      "/dev/null",
      "new-session",
      "-d",
      "-s",
      "claude",
      "-x",
      "140",
      "-y",
      "45",
      "-c",
      `${root}/cwd`,
      argv.map(quote).join(" "),
    ],
    { env }
  );
  if (launched.exitCode !== 0)
    throw new Error(
      `The actual terminal did not start: ${new TextDecoder().decode(launched.stderr)}`
    );
}
const child = terminal
  ? Bun.spawn(["tmux", "-u", "-S", tmux, "wait-for", "host-records-terminal-end"], {
      env,
      stdin: "ignore",
      stdout: "ignore",
      stderr,
    })
  : Bun.spawn([legion, "claude-bridge", "--", ...argv], {
      cwd: `${root}/cwd`,
      env,
      stdin: "pipe",
      stdout: openSync(raw, "a", 0o600),
      stderr,
    });
function inboxes(): string[] {
  const base = `${root}/tmp`;
  return readdirSync(base)
    .filter((name) => name.startsWith("legion-claude-"))
    .map((name) => join(base, name, "inbox.sock"))
    .filter(existsSync);
}
async function connected(path?: string): Promise<Socket | undefined> {
  for (const end = Date.now() + 30_000; Date.now() < end; await Bun.sleep(50)) {
    for (const candidate of path === undefined ? inboxes() : [path]) {
      const socket = createConnection(candidate);
      const open = Promise.withResolvers<boolean>();
      socket.once("error", () => open.resolve(false));
      socket.once("connect", () => open.resolve(true));
      if (await open.promise) return socket;
      socket.destroy();
    }
  }
  return undefined;
}
function transcript(): string | undefined {
  const projects = `${config}/projects`;
  if (!existsSync(projects)) return undefined;
  return readdirSync(projects)
    .map((name) => `${projects}/${name}/${session}.jsonl`)
    .find(existsSync);
}
function screen(): string {
  const shown = Bun.spawnSync(
    ["tmux", "-u", "-S", tmux, "capture-pane", "-p", "-S", "-", "-t", "claude"],
    { env }
  );
  if (shown.exitCode === 0) {
    output = new TextDecoder().decode(shown.stdout);
    writeFileSync(raw, output);
  }
  return output;
}
async function shows(expected: (text: string) => boolean, ms: number): Promise<boolean> {
  for (const end = Date.now() + ms; Date.now() < end; await Bun.sleep(100))
    if (expected(screen())) return true;
  return false;
}
function press(...keys: string[]): boolean {
  return (
    Bun.spawnSync(["tmux", "-u", "-S", tmux, "send-keys", "-t", "claude", ...keys], { env })
      .exitCode === 0
  );
}
const server = Bun.serve({
  hostname: launch.bind ?? "127.0.0.1",
  port: launch.controlPort ?? 0,
  idleTimeout: 0,
  async fetch(request) {
    if (request.headers.get("x-host-records-run") !== launch.run)
      return new Response(null, { status: 403 });
    const url = new URL(request.url);
    if (request.method === "GET" && url.pathname === "/state") {
      if (terminal) screen();
      return Response.json({
        pid: child.pid,
        wrapperPid: process.pid,
        exited: child.exitCode,
        inbox: inboxes().at(0),
        keeper: process.env.LEGION_CLAUDE_SAVE_SOCKET,
        transcript: transcript(),
        config,
        session,
        terminal,
        prompt: /for shortcuts|shift\+tab|❯/.test(output),
        screen: terminal ? output.slice(-4_000) : undefined,
        records: recordsFile,
      });
    }
    if (request.method === "POST" && url.pathname === "/prompt") {
      const { content } = await request.json();
      if (typeof content !== "string") return new Response("content must be text", { status: 400 });
      if (terminal) {
        const type = (...keys: string[]): void => {
          if (!press(...keys)) throw new Error("The actual terminal refused its composer input");
        };
        if (
          !(await shows((text) => text.includes("❯") && !text.includes("esc to interrupt"), 60_000))
        )
          return new Response(`The terminal was never idle:\n${screen()}`, { status: 409 });
        type("-l", content);
        if (
          !(await shows(
            (text) => text.replace(/\s/g, "").includes(content.replace(/\s/g, "").slice(-24)),
            20_000
          ))
        )
          return new Response(`The composer did not take the text:\n${screen()}`, { status: 409 });
        type("Enter");
        return Response.json({ submitted: true });
      }
      const id = crypto.randomUUID();
      (child.stdin as Bun.FileSink).write(
        `${JSON.stringify({ type: "prompt", id, message: content })}\n`
      );
      return Response.json({ submitted: true, bridgePrompt: id });
    }
    if (request.method === "POST" && url.pathname === "/escape") {
      press("Escape");
      return (await shows((text) => !text.includes("esc to interrupt"), 20_000))
        ? Response.json({ ended: true })
        : new Response(`Escape did not end the turn:\n${screen()}`, { status: 409 });
    }
    if (request.method === "POST" && url.pathname === "/keys") {
      const { keys } = await request.json();
      return press(...keys)
        ? Response.json({ pressed: true })
        : new Response("The terminal took no key", { status: 409 });
    }
    if (request.method === "POST" && url.pathname === "/close") {
      let presses = 0;
      for (const end = Date.now() + 20_000; Date.now() < end; await Bun.sleep(500)) {
        if (!press("C-c")) return Response.json({ presses });
        presses += 1;
      }
      return new Response(`Ctrl-C did not end the terminal:\n${screen()}`, { status: 409 });
    }
    if (request.method === "POST" && url.pathname === "/socket") {
      const { kind, body } = await request.json();
      if (kind === "keeper" && !process.env.LEGION_CLAUDE_SAVE_SOCKET)
        return new Response("The real host has no keeper socket", { status: 503 });
      const socket = await connected(
        kind === "keeper" ? process.env.LEGION_CLAUDE_SAVE_SOCKET : undefined
      );
      if (!socket) return new Response("The real host has no requested socket", { status: 503 });
      const answer = Promise.withResolvers<any>();
      let pending = "";
      socket.once("error", answer.reject);
      socket.on("data", (bytes) => {
        pending += bytes;
        for (let end = pending.indexOf("\n"); end >= 0; end = pending.indexOf("\n")) {
          const row = JSON.parse(pending.slice(0, end));
          pending = pending.slice(end + 1);
          if (row.id === body.id || row.requestId === body.requestId) answer.resolve(row);
        }
      });
      socket.write(`${JSON.stringify(body)}\n`);
      const timeout = setTimeout(
        () => answer.reject(new Error("The actual socket did not answer in 30 seconds")),
        30_000
      );
      try {
        return Response.json(await answer.promise);
      } finally {
        clearTimeout(timeout);
        socket.destroy();
      }
    }
    if (request.method === "GET" && url.pathname === "/files") {
      const file = url.searchParams.get("name");
      const allowed: Record<string, string | undefined> = {
        transcript: transcript(),
        records: recordsFile,
        events: `${root}/proof/events.jsonl`,
        keeperEvents: `${root}/proof/keeper-events.jsonl`,
        output: raw,
      };
      if (!file || !(file in allowed))
        return new Response("Unknown evidence file", { status: 400 });
      if (terminal && file === "output") screen();
      const path = allowed[file];
      if (!path || !existsSync(path)) return new Response(null, { status: 404 });
      return new Response(Bun.file(path));
    }
    if (request.method === "POST" && url.pathname === "/control") {
      const body = await request.json();
      writeFileSync(`${root}/proof/control.json`, JSON.stringify(body));
      return Response.json({ written: true });
    }
    if (request.method === "POST" && url.pathname === "/clear-control") {
      rmSync(`${root}/proof/control.json`, { force: true });
      return Response.json({ cleared: true });
    }
    if (request.method === "POST" && url.pathname === "/inbox-sequence") {
      const { inputs, waitMs } = await request.json();
      if (!Array.isArray(inputs) || !Number.isSafeInteger(waitMs) || waitMs < 1 || waitMs > 120000)
        return new Response("Invalid inbox sequence", { status: 400 });
      const socket = await connected();
      if (!socket) return new Response("The bridge has no inbox", { status: 503 });
      socket.on("error", () => {});
      const answers: unknown[] = [];
      let pending = "";
      socket.on("data", (bytes) => {
        pending += bytes;
        for (let end = pending.indexOf("\n"); end >= 0; end = pending.indexOf("\n")) {
          answers.push({ at: Date.now(), answer: JSON.parse(pending.slice(0, end)) });
          pending = pending.slice(end + 1);
        }
      });
      for (const input of inputs) socket.write(`${JSON.stringify(input)}\n`);
      await Bun.sleep(waitMs);
      socket.destroy();
      return Response.json({ answers });
    }
    return new Response("Unknown proof operation", { status: 404 });
  },
});
console.log(
  JSON.stringify({ ready: true, pid: child.pid, port: server.port, session, runtimeDirectory, sockets })
);
for (const signal of ["SIGTERM", "SIGINT"] as const)
  process.on(signal, () => {
    child.kill("SIGKILL");
    void server.stop(true);
  });
await child.exited;
console.log(JSON.stringify({ exited: child.exitCode, signal: child.signalCode }));
