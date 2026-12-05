// Manual real-stack proof. Only the model and HTTP fault boundaries are fixtures.
// Neither requests, credentials, process environments nor transcript text are printed.
import {
  closeSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  openSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  renameSync,
  writeFileSync,
  writeSync,
} from "node:fs";
import { createRequire } from "node:module";
import { join, resolve } from "node:path";
import type {
  BrowserContext,
  BrowserType,
} from "../../packages/dispatch/node_modules/@playwright/test";
import { ownMessages } from "../../packages/pi-shared/test/omp-harness";
import { until as waitFor } from "../../packages/test-fixtures/src/wait";

const baseline = "2dcdc1fc374ac81ef626755519de2fc1f4b8cfa2";
const receiptBaseline = "788189e8ec62ae94aeca69ce19c765d5a5eea303";
const [mode, selection = "all", ...extra] = process.argv.slice(2);
if (
  (mode !== "head" && mode !== "baseline" && mode !== "receipt-baseline") ||
  !["all", "silent-command", "command-completion"].includes(selection) ||
  extra.length > 0 ||
  (mode === "receipt-baseline" && selection !== "silent-command") ||
  (mode === "baseline" && selection !== "all")
)
  throw new Error(
    "usage: bun scripts/e2e/envoy-session-recovery.ts head [all|silent-command|command-completion] | baseline | receipt-baseline silent-command"
  );
const buildFrom =
  mode === "baseline" ? baseline : mode === "receipt-baseline" ? receiptBaseline : undefined;
const root = resolve(import.meta.dir, "../..");
const temporary = process.env.TMPDIR;
const upstream = process.env.ANTHROPIC_BASE_URL;
if (!temporary || !upstream || !process.env.LEGION_TEST_PG_DSN)
  throw new Error("TMPDIR, ANTHROPIC_BASE_URL and the pod's LEGION_TEST_PG_DSN are required");
// One guard for the complete manual proof; the receipt deadline remains the server's setting.
process.env.LEGION_PROOF_DEADLINE_MS ??= String(Date.now() + 60 * 60_000);
// The pre-fix bridge puts its Unix socket below this directory; keep that path below 108 bytes.
const evidence = mkdtempSync(join(temporary, `sr-${mode}-`));
const emit = (record: object) => {
  const line = `${JSON.stringify({ at: Date.now(), ...record })}\n`;
  writeSync(events, line);
  process.stdout.write(line);
};
const events = openSync(join(evidence, "proof.jsonl"), "a", 0o600);
emit({ kind: "starting", mode, selection, buildFrom, evidence });
const stack = join(evidence, "stack");
mkdirSync(stack);
for (const directory of ["model-events", "cache", "home", "screenshots"])
  mkdirSync(join(evidence, directory));
interface OwnedProcess {
  pid: number;
  start: string;
}
const processStart = (pid: number): string | undefined => {
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    const fields = stat.slice(stat.lastIndexOf(") ") + 2).split(" ");
    return fields[0] === "Z" ? undefined : fields[19];
  } catch {
    return undefined;
  }
};
const recordProcess = (pid: number): OwnedProcess => {
  const start = processStart(pid);
  if (!start) throw new Error(`owned process ${pid} exited before its start was recorded`);
  return { pid, start };
};
const alive = (owned: OwnedProcess): boolean => processStart(owned.pid) === owned.start;
const stopGroup = async (owned: OwnedProcess, signal: "SIGTERM" | "SIGKILL") => {
  if (!alive(owned)) return;
  const stopped = Bun.spawn(
    [
      "bash",
      "-c",
      `cd -- "$LEGION_WORKSPACE" && . "$1"
pid=$2
start=$3
signal=$4
started_at[$pid]=$start
[ "$(proc_start "$pid")" = "$start" ] || exit 0
if [ "$(proc_group "$pid")" = "$pid" ]; then
  signal_group "$pid" "$signal"
else
  freeze_if "$pid" "$start" "$signal" || true
fi`,
      "recovery-signal",
      join(root, "scripts/e2e/lib/process-tree.sh"),
      String(owned.pid),
      owned.start,
      signal.slice(3),
    ],
    {
      cwd: root,
      env: { ...process.env, LEGION_WORKSPACE: root },
      stdout: "ignore",
      stderr: "inherit",
    }
  );
  if ((await stopped.exited) !== 0) throw new Error("recorded process signal failed");
  await waitFor("the actual session process to exit", () => !alive(owned));
  emit({ kind: "process-ended", pid: owned.pid, signal });
};

// The original hybrid model's setup goes upstream (Claude's deferred MCP tools need ToolSearch).
// All later steps answer locally. A held step is released explicitly, never by a readiness sleep.
const modelHolds = new Map<string, PromiseWithResolvers<void>>();
const model = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  idleTimeout: 0,
  async fetch(request) {
    const url = new URL(request.url);
    const text = await request.text();
    type Block = { type: string; text?: string };
    const parsed = JSON.parse(text || "{}");
    const messages = ownMessages(parsed) as { role: string; content: string | Block[] }[];
    let input = "";
    for (let i = messages.length - 1; i >= 0; i--) {
      const message = messages[i];
      if (message.role !== "user") continue;
      if (typeof message.content === "string") {
        input = message.content;
        break;
      }
      if (message.content.some((block: Block) => block.type === "tool_result")) continue;
      input = message.content
        .filter((block: Block) => block.type === "text")
        .map((block: Block) => block.text ?? "")
        .join("\n");
      if (input) break;
    }
    if (
      /Call (\w+) with topics (\[[^\n]*?\])\. Then call (\w+) with role "([^"]+)"\./.test(input)
    ) {
      const headers = new Headers(request.headers);
      for (const name of ["host", "content-length", "connection", "accept-encoding"])
        headers.delete(name);
      const answer = await fetch(upstream.replace(/\/$/, "") + url.pathname + url.search, {
        method: request.method,
        headers,
        body: text,
      });
      const outgoing = new Headers(answer.headers);
      for (const name of ["content-encoding", "content-length", "transfer-encoding"])
        outgoing.delete(name);
      return new Response(answer.body, { status: answer.status, headers: outgoing });
    }
    if (url.pathname === "/v1/messages/count_tokens") return Response.json({ input_tokens: 5 });
    if (url.pathname !== "/v1/messages") return new Response(null, { status: 404 });
    const marker = /hold-evidence-([a-z0-9-]+)/.exec(input)?.[1];
    if (marker && !existsSync(join(evidence, "model-events", `${marker}.ended`))) {
      let hold = modelHolds.get(marker);
      if (!hold) {
        hold = Promise.withResolvers<void>();
        modelHolds.set(marker, hold);
        writeFileSync(join(evidence, "model-events", `${marker}.started`), `${Date.now()}\n`);
      }
      await hold.promise;
      writeFileSync(join(evidence, "model-events", `${marker}.ended`), `${Date.now()}\n`);
    }
    const id = `msg_${crypto.randomUUID()}`;
    const response = [
      {
        type: "message_start",
        message: {
          id,
          type: "message",
          role: "assistant",
          model: parsed.model,
          content: [],
          stop_reason: null,
          stop_sequence: null,
          usage: { input_tokens: 5, output_tokens: 1 },
        },
      },
      { type: "content_block_start", index: 0, content_block: { type: "text", text: "" } },
      { type: "content_block_delta", index: 0, delta: { type: "text_delta", text: "ok" } },
      { type: "content_block_stop", index: 0 },
      {
        type: "message_delta",
        delta: { stop_reason: "end_turn", stop_sequence: null },
        usage: { output_tokens: 1 },
      },
      { type: "message_stop" },
    ];
    return new Response(
      response.map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`).join(""),
      { headers: { "Content-Type": "text/event-stream" } }
    );
  },
});

// Match the original UI-capable Oh My Pi launch: drop only --no-ui, not a host/plugin argument.
const omp = process.env.SESSION_DELIVERY_OMP ?? "/opt/omp/bin/omp";
if (!omp.startsWith("/") || !existsSync(omp))
  throw new Error("SESSION_DELIVERY_OMP must name the real absolute Oh My Pi executable");
const wrapper = join(evidence, "omp-ui");
// isolated_exec keeps no caller-only variable; bake only the real executable's path into it.
writeFileSync(
  wrapper,
  `#!/usr/bin/env bash\nargs=()\nfor arg in "$@"; do [[ "$arg" == --no-ui ]] || args+=("$arg"); done\nexec '${omp.replaceAll("'", "'\\''")}' "\${args[@]}"\n`,
  { mode: 0o700 }
);
const harness = Bun.spawn(
  // freeze_if briefly stops its target. Keep the harness out of the controller's process group.
  [
    "setsid",
    "bash",
    "-c",
    'cd -- "$LEGION_WORKSPACE" && exec bash scripts/e2e/envoy-session-delivery.sh --serve "$@"',
    "recovery",
    ...(buildFrom === undefined ? [] : ["--build-from", buildFrom, "--dispatch-from-build"]),
  ],
  {
    cwd: root,
    env: {
      ...process.env,
      LEGION_WORKSPACE: root,
      GOMAXPROCS: "2",
      GOCACHE: process.env.GOCACHE ?? join(evidence, "cache/go-build"),
      GOMODCACHE: process.env.GOMODCACHE ?? join(evidence, "cache/go-mod"),
      BUN_INSTALL_CACHE_DIR: process.env.BUN_INSTALL_CACHE_DIR ?? join(evidence, "cache/bun"),
      SESSION_DELIVERY_EVIDENCE_DIR: stack,
      SESSION_DELIVERY_OMP: wrapper,
      SESSION_DELIVERY_HEARTBEAT_MS: "1000",
      SESSION_DELIVERY_LIVE_WINDOW: "10s",
      SESSION_DELIVERY_GONE_HORIZON: "30s",
      SESSION_DELIVERY_REAP_INTERVAL: "1s",
      ANTHROPIC_BASE_URL: model.url.origin,
    },
    stdout: Bun.file(join(evidence, "stack.log")),
    stderr: Bun.file(join(evidence, "stack-stderr.log")),
  }
);
const harnessProcess = recordProcess(harness.pid);

interface Attempt {
  attempt: number;
  state: string;
  accepted_as?: string | null;
  accepted_at?: string | null;
  write_receipt?: string | null;
  written_at?: string | null;
  reply_id?: string | null;
}
interface Stored {
  id: string;
  author: { kind: string; id: string };
  in_reply_to: string | null;
  body: string;
  deliveries?: Attempt[];
}
let dispatch = "";
const getThread = async (id: string): Promise<{ message: Stored; replies: Stored[] }> => {
  const answer = await fetch(`${dispatch}/api/v1/messages/${id}`, {
    headers: { "X-Dispatch-User": "live-delivery" },
  });
  if (!answer.ok) throw new Error(`stored thread read returned ${answer.status}`);
  return answer.json();
};
const latest = async (id: string): Promise<Attempt> => {
  const thread = await getThread(id);
  const row = [thread.message, ...(thread.replies ?? [])]
    .find((message) => message.id === id)
    ?.deliveries?.at(-1);
  if (!row) throw new Error(`no stored delivery for ${id}`);
  return row;
};

// Capture only this rig's real processes. The environment is passed to their resumes, never logged.
interface SessionProcess extends OwnedProcess {
  argv: string[];
  env: Record<string, string>;
  cwd: string;
}
const ownedProcesses = new Map<number, OwnedProcess>();
const processFor = (owned: OwnedProcess, host: "pi" | "cc"): SessionProcess => {
  const { pid, start } = owned;
  if (!Number.isInteger(pid) || pid <= 1 || !/^\d+$/.test(start) || !alive(owned))
    throw new Error(`the recorded ${host} process has ended or changed identity`);
  const argv = readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0").filter(Boolean);
  const belongs =
    host === "pi"
      ? argv.includes("--session-dir") && argv.includes(join(stack, "sessions/pi/sessions"))
      : argv.includes("claude-bridge") && argv.includes(join(stack, "sessions/cc/config/mcp.json"));
  if (!belongs || !alive(owned))
    throw new Error(`the recorded ${host} process is not this rig's child`);
  const env = Object.fromEntries(
    readFileSync(`/proc/${pid}/environ`, "utf8")
      .split("\0")
      .filter(Boolean)
      .map((value) => {
        const equal = value.indexOf("=");
        return [value.slice(0, equal), value.slice(equal + 1)];
      })
  );
  const current = { pid, start, argv, env, cwd: readlinkSync(`/proc/${pid}/cwd`) };
  if (!alive(owned)) throw new Error(`the recorded ${host} process changed during capture`);
  ownedProcesses.set(pid, current);
  return current;
};
type Gate = {
  kind: "accept" | "reply";
  id?: string;
  release: PromiseWithResolvers<void>;
};
let gate: Gate | undefined;
const holds = new Set<Gate>();
const wire: object[] = [];
const proxy = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  idleTimeout: 0,
  async fetch(request) {
    const url = new URL(request.url);
    const body =
      request.method === "GET" || request.method === "HEAD" ? undefined : await request.text();
    const match = /^\/api\/v1\/messages\/([0-9a-f-]{36})\/(deliveries\/\d+\/accept|reply)$/.exec(
      url.pathname
    );
    const kind = match?.[2] === "reply" ? "reply" : "accept";
    if (
      match &&
      request.method === "POST" &&
      gate?.kind === kind &&
      (kind === "reply" ||
        !url.searchParams.has("write_receipt") ||
        url.searchParams.get("write_receipt") === "required")
    ) {
      const held = gate;
      gate = undefined;
      held.id = match[1];
      emit({ kind: "http-held", boundary: kind, id: match[1] });
      await held.release.promise;
      if (kind === "reply") return new Response(null, { status: 503 });
    }
    const answer = await fetch(new URL(url.pathname + url.search, dispatch), {
      method: request.method,
      headers: request.headers,
      body,
    });
    if (match) {
      const row = {
        at: Date.now(),
        kind,
        id: match[1],
        receipt: url.searchParams.get("write_receipt"),
        status: answer.status,
      };
      wire.push(row);
      writeFileSync(join(evidence, "http.json"), JSON.stringify(wire));
    }
    const headers = new Headers(answer.headers);
    for (const name of ["content-encoding", "content-length", "transfer-encoding"])
      headers.delete(name);
    return new Response(answer.body, { status: answer.status, headers });
  },
});
const arm = (kind: Gate["kind"]) => {
  if (gate) throw new Error("an HTTP gate is already armed");
  gate = { kind, release: Promise.withResolvers<void>() };
  holds.add(gate);
  return gate;
};
const requireCondition = (condition: boolean, reason: string) => {
  if (!condition) throw new Error(reason);
};
const inputs: number[] = [];
const originals = new Map<string, string>();
let context: BrowserContext | undefined;
let closeBus: (() => Promise<void>) | undefined;
let generation = 0;
const failures: unknown[] = [];

try {
  await waitFor("the owned harness's separate session and process group", () => {
    if (!alive(harnessProcess))
      throw new Error(`stack exited before isolation; evidence ${evidence}`);
    const stat = readFileSync(`/proc/${harnessProcess.pid}/stat`, "utf8");
    const fields = stat.slice(stat.lastIndexOf(") ") + 2).split(" ");
    return fields[2] === String(harnessProcess.pid) && fields[3] === String(harnessProcess.pid);
  });
  await waitFor("the served stack (not merely an open port)", () => {
    if (harness.exitCode !== null)
      throw new Error(`stack exited ${harness.exitCode}; evidence ${evidence}`);
    return existsSync(join(stack, "serve.json"));
  });
  const manifest = JSON.parse(readFileSync(join(stack, "serve.json"), "utf8")) as {
    pi: OwnedProcess & { session: string };
    cc: OwnedProcess & { session: string };
  };
  const initialProcesses = {
    pi: processFor(manifest.pi, "pi"),
    cc: processFor(manifest.cc, "cc"),
  };
  const configPaths = {
    pi: join(stack, "sessions/pi/home/.config/legion/envoy.json"),
    cc: join(stack, "sessions/cc/config/envoy.json"),
  };
  const configs = Object.fromEntries(
    Object.entries(configPaths).map(([host, path]) => {
      const text = readFileSync(path, "utf8");
      originals.set(path, text);
      return [host, JSON.parse(text)];
    })
  );
  dispatch = configs.pi.dispatch.serverUrl;
  requireCondition(
    /^http:\/\/127\.0\.0\.1:\d+$/.test(dispatch),
    "the stack must use a loopback Dispatch"
  );
  for (const host of ["pi", "cc"] as const) {
    const path = configPaths[host];
    writeFileSync(
      `${path}.recovery`,
      JSON.stringify({
        ...configs[host],
        dispatch: { ...configs[host].dispatch, serverUrl: proxy.url.origin },
      }),
      { mode: 0o600 }
    );
    renameSync(`${path}.recovery`, path);
  }
  const require = createRequire(join(root, "packages/dispatch/package.json"));
  const { chromium } = require("@playwright/test") as { chromium: BrowserType };
  const { connect } = require("nats");
  const nats = await connect({ servers: configs.pi.envoy.natsUrls });
  closeBus = nats.close.bind(nats);
  const manager = await nats.jetstreamManager();
  const drained = async (session: string) => {
    const info = await manager.consumers.info("ENVOY_NOTIFICATIONS", `s-${session}`);
    return info.num_ack_pending === 0 && info.num_pending === 0;
  };
  const profile = join(evidence, "chromium");
  context = await chromium.launchPersistentContext(profile, {
    executablePath: process.env.SESSION_RECOVERY_CHROMIUM ?? "/usr/local/bin/chromium",
    args: ["--no-sandbox", "--remote-debugging-port=0"],
    extraHTTPHeaders: { "X-Dispatch-User": "live-delivery" },
  });
  const page = await context.newPage();
  const debugPort = Number(
    readFileSync(join(profile, "DevToolsActivePort"), "utf8").split("\n")[0]
  );
  if (!Number.isInteger(debugPort) || debugPort < 1) throw new Error("Chromium has no debug port");
  emit({
    kind: "stack-ready",
    mode,
    selection,
    baseline: buildFrom,
    evidence,
    cdp: `http://127.0.0.1:${debugPort}`,
  });

  const hosts = selection === "silent-command" ? (["pi"] as const) : (["cc", "pi"] as const);
  for (const host of hosts) {
    let current = initialProcesses[host];
    const initial = current;
    const home = join(stack, "sessions", host);
    let input = join(home, "stdin");
    let session = manifest[host].session;
    const transcriptFiles = (): string[] =>
      host === "pi"
        ? readdirSync(join(home, "sessions"))
            .filter((file) => file.endsWith(".jsonl"))
            .map((file) => join(home, "sessions", file))
        : readdirSync(join(home, "config/projects")).flatMap((directory) =>
            readdirSync(join(home, "config/projects", directory))
              .filter((file) => file.endsWith(".jsonl"))
              .map((file) => join(home, "config/projects", directory, file))
          );
    requireCondition(typeof session === "string" && session.length > 0, "missing real session ID");
    const rpc = (frame: object) => {
      const descriptor = openSync(input, "w");
      try {
        writeSync(descriptor, `${JSON.stringify(frame)}\n`);
      } finally {
        closeSync(descriptor);
      }
    };
    const registry = async () => {
      const answer = await fetch(`${configs[host].envoy.url}/v1/registry/${session}`);
      return answer.ok && (await answer.json()).state === "live";
    };
    const lastSeen = async (): Promise<number> => {
      const answer = await fetch(`${configs[host].envoy.url}/v1/registry/${session}`);
      requireCondition(answer.ok, "the heartbeat registry read failed");
      const row = await answer.json();
      requireCondition(
        row.state === "live" && Number.isFinite(row.last_seen),
        "the heartbeat registry read has no live registration time"
      );
      return row.last_seen;
    };
    const gone = async () => {
      const answer = await fetch(
        `${configs[host].envoy.url}/v1/registry/${session}?include=unresponsive`
      );
      return answer.status === 404 && (await answer.json()).state === "gone";
    };
    const start = async (resume: boolean) => {
      const argv = [...initial.argv];
      const oldResume = argv.indexOf("--resume");
      if (oldResume >= 0) argv.splice(oldResume, 2);
      if (host === "cc") {
        const flag = argv.indexOf("--session-id");
        argv[flag] = resume ? "--resume" : "--session-id";
        if (!resume) session = crypto.randomUUID();
        argv[flag + 1] = session;
      } else if (resume) {
        const file = transcriptFiles().find((file) => file.endsWith(`_${session}.jsonl`));
        if (!file) throw new Error("missing the actual Oh My Pi resume file");
        argv.push("--resume", file);
      }
      const directory = join(evidence, `process-${host}-${++generation}`);
      mkdirSync(directory);
      input = join(directory, "stdin");
      const made = Bun.spawnSync(["mkfifo", input]);
      requireCondition(made.exitCode === 0, "mkfifo failed");
      const descriptor = openSync(input, "r+");
      inputs.push(descriptor);
      const child = Bun.spawn(["setsid", ...argv], {
        cwd: initial.cwd,
        env: initial.env,
        stdin: descriptor,
        stdout: Bun.file(join(directory, "rpc.log")),
        stderr: Bun.file(join(directory, "stderr.log")),
      });
      const owned = recordProcess(child.pid);
      ownedProcesses.set(owned.pid, owned);
      const frames = () =>
        readFileSync(join(directory, "rpc.log"), "utf8")
          .split("\n")
          .flatMap((line) => {
            try {
              return [JSON.parse(line)];
            } catch {
              return [];
            }
          });
      if (host === "pi") {
        rpc({ type: "get_state", id: "recovery-state" });
        await waitFor("the resumed Oh My Pi RPC state", () => {
          const rows = frames();
          const answer = rows.find((row) => row.type === "response" && row.id === "recovery-state");
          if (!answer) return false;
          requireCondition(answer.success, "Oh My Pi refused the recovery state request");
          requireCondition(
            typeof answer.data?.sessionId === "string" &&
              (!resume || answer.data.sessionId === session),
            "Oh My Pi did not return the expected session ID"
          );
          session = answer.data.sessionId;
          return true;
        });
        if (!resume) {
          // Pi does not persist an empty session. Finish a distinct native turn before any Send.
          const bootstrap = `recovery-bootstrap-${crypto.randomUUID()}`;
          rpc({ type: "prompt", id: bootstrap, message: `${bootstrap}. Reply ok.` });
          await waitFor("the fresh Oh My Pi bootstrap to finish and persist", () => {
            if (!alive(owned))
              throw new Error("Oh My Pi exited during the fresh-session bootstrap");
            const rows = frames();
            const answer = rows.find((row) => row.type === "response" && row.id === bootstrap);
            if (!answer) return false;
            requireCondition(answer.success, "Oh My Pi refused the fresh-session bootstrap");
            if (!rows.some((row) => row.type === "agent_end" && row.isTerminal !== false))
              return false;
            const file = transcriptFiles().find((file) => file.endsWith(`_${session}.jsonl`));
            if (!file) return false;
            const entries = readFileSync(file, "utf8")
              .split("\n")
              .slice(0, -1)
              .map((line) => JSON.parse(line));
            const user = entries.findIndex(
              (row) =>
                row.type === "message" &&
                row.message?.role === "user" &&
                JSON.stringify(row.message.content).includes(bootstrap)
            );
            return (
              user >= 0 &&
              entries
                .slice(user + 1)
                .some(
                  (row) =>
                    row.type === "message" &&
                    row.message?.role === "assistant" &&
                    row.message.stopReason === "stop"
                )
            );
          });
          emit({ kind: "bootstrap-persisted", host, session, pid: owned.pid });
        }
      } else if (!resume) {
        rpc({ type: "prompt", id: `recovery-start-${generation}`, message: "Reply ok." });
      }
      await waitFor("the actual session to register live", registry);
      current = processFor(owned, host);
      requireCondition(alive(current), "resumed process exited before registration");
      emit({ kind: "process-started", host, session, pid: current.pid, resume });
    };
    const open = async () => {
      await page.goto(`${dispatch}/agents/${session}/live`);
      await page.getByRole("combobox", { name: "Delivery mode" }).selectOption("steer");
      await page.getByTestId("agent-composer").waitFor();
    };
    const send = async (body: string): Promise<string> => {
      const composer = page.getByTestId("agent-composer");
      await composer.locator("textarea").fill(body);
      const [response] = await Promise.all([
        page.waitForResponse(
          (answer) =>
            answer.request().method() === "POST" &&
            new URL(answer.url()).pathname === `/api/v1/agents/${session}/messages`
        ),
        composer.getByRole("button", { name: "Send", exact: true }).click(),
      ]);
      requireCondition(response.ok(), `browser Send returned ${response.status()}`);
      const { id } = await response.json();
      emit({ kind: "send", host, session, id });
      return id;
    };
    const counts = (token: string) => {
      const kinds: Record<string, number> = {};
      for (const file of transcriptFiles()) {
        for (const line of readFileSync(file, "utf8").split("\n").slice(0, -1)) {
          if (!line.includes(token)) continue;
          const row = JSON.parse(line);
          const isUser =
            host === "pi"
              ? row.type === "message" && row.message?.role === "user"
              : row.type === "user" && !row.isMeta && row.message?.role === "user";
          const isCard =
            host === "pi"
              ? row.type === "custom_message" && row.customType === "envoy-message"
              : row.type === "user" &&
                row.message?.role === "user" &&
                /envoy:|<channel\b/.test(JSON.stringify(row.message.content));
          const queuedCard =
            host === "cc" &&
            row.type === "attachment" &&
            row.attachment?.type === "queued_command" &&
            /envoy:|<channel\b/.test(JSON.stringify(row.attachment.prompt));
          if (!isUser && !isCard && !queuedCard) continue;
          const kind = isCard || queuedCard ? "card" : "user";
          kinds[kind] = (kinds[kind] ?? 0) + 1;
        }
      }
      const users = kinds.user ?? 0;
      const cards = kinds.card ?? 0;
      return { users, cards, kinds };
    };
    const requireUnwrittenRefusal = async (id: string, token: string) => {
      const receipt = await latest(id);
      const native = counts(token);
      requireCondition(
        native.users === 0 && receipt.write_receipt !== "written" && !receipt.written_at,
        `invalid ${host} slash-refusal premise: a native user row or written receipt exists for ${id}`
      );
      requireCondition(!receipt.reply_id, "the held slash refusal already has a stored reply");
      return { ...native, receipt };
    };
    const once = async (id: string, token: string) => {
      await waitFor("exactly one actual native user row", () => counts(token).users === 1);
      await waitFor(
        "the stored native receipt",
        async () => (await latest(id)).write_receipt === "written"
      );
      await waitFor("the real session consumer to acknowledge every pending frame", () =>
        drained(session)
      );
      await waitFor("one visible native Send with no stale failure notice", async () => {
        const row = page.getByTestId("agent-message-user").filter({ hasText: token });
        return (await row.count()) === 1 && (await row.getByText(/Not delivered:/).count()) === 0;
      });
      requireCondition(counts(token).users === 1, "the Send acquired a second native user row");
      requireCondition(counts(token).cards === 0, "the native Send also became a card");
      await page.screenshot({ path: join(evidence, "screenshots", `${host}-${id}-written.png`) });
      emit({ kind: "native-once", host, id, ...counts(token), receipt: await latest(id) });
    };
    const expire = async (id: string) => {
      const accepted = await latest(id);
      requireCondition(accepted.accepted_as === "user_turn", "the real accept did not commit");
      requireCondition(
        accepted.write_receipt !== "written" && !accepted.written_at,
        "a written native Send cannot enter the unconfirmed-expiry proof"
      );
      if (mode === "head") {
        await waitFor(
          "Dispatch's persisted unconfirmed outcome",
          async () => (await latest(id)).write_receipt === "unconfirmed"
        );
        await page
          .locator(`[data-message-id="dispatch:${id}"]`)
          .getByTestId("agent-delivery-notice")
          .filter({ hasText: /Not delivered:.*may still arrive if the session resumes/s })
          .waitFor();
        requireCondition(
          await page.getByTestId("agent-composer").locator("textarea").isEditable(),
          "expiry suppressed the new-message composer"
        );
      } else {
        const deadline = Date.parse(accepted.accepted_at ?? "") + 35_000;
        requireCondition(Number.isFinite(deadline), "baseline did not really accept this attempt");
        await waitFor("the unchanged baseline past the local bound", () => Date.now() >= deadline);
        const row = await latest(id);
        requireCondition(
          row.accepted_as === "user_turn" &&
            row.write_receipt == null &&
            row.state !== "failed" &&
            !row.reply_id,
          "baseline did not preserve accepted-without-word"
        );
        requireCondition(
          (await page.getByTestId("agent-delivery-notice").count()) === 0,
          "baseline unexpectedly showed a recovery notice"
        );
      }
      await page.screenshot({ path: join(evidence, "screenshots", `${host}-${id}-deadline.png`) });
      emit({ kind: "deadline-outcome", host, id, mode, receipt: await latest(id) });
    };
    await open();
    if (host === "cc" && selection === "all") {
      const token = `recovery-${crypto.randomUUID()}`;
      const marker = `${token}-hold`;
      const first = await send(`hold-evidence-${marker}. Reply ok.`);
      await waitFor("the Send's actual model step", () => modelHolds.has(marker));
      await waitFor("the held Send's persisted native user row", () => counts(marker).users === 1);
      await stopGroup(current, "SIGTERM");
      const stoppedToken = `recovery-${crypto.randomUUID()}`;
      const stopped = await send(`${stoppedToken}. Reply ok.`);
      await start(true);
      modelHolds.get(marker)?.resolve();
      if (mode === "head") {
        await once(first, marker);
        await once(stopped, stoppedToken);
      } else {
        await waitFor(
          "the baseline's native Send to be replayed as a card",
          () => counts(marker).users >= 1 && counts(marker).cards >= 1
        );
        await waitFor("the baseline consumer to settle the duplicate", () => drained(session));
        emit({ kind: "baseline-duplicate", host, id: first, ...counts(marker) });
        await waitFor("the Send published while stopped", () => counts(stoppedToken).users >= 1);
      }
    }
    if (host === "pi" && mode === "head" && selection === "all") {
      const token = `recovery-${crypto.randomUUID()}`;
      const id = await send(`/unknown-${token}. Reply ok.`);
      await once(id, token);
      await waitFor("the unknown slash prompt's completed native assistant turn", () =>
        transcriptFiles().some((file) => {
          const entries = readFileSync(file, "utf8")
            .split("\n")
            .slice(0, -1)
            .map((line) => JSON.parse(line));
          const user = entries.findIndex(
            (row) =>
              row.type === "message" && row.message?.role === "user" && row.message.tag === id
          );
          return (
            user >= 0 &&
            entries
              .slice(user + 1)
              .some(
                (row) =>
                  row.type === "message" &&
                  row.message?.role === "assistant" &&
                  row.message.stopReason === "stop"
              )
          );
        })
      );
      const completedAtRegistration = await lastSeen();
      await waitFor(
        "Pi's heartbeat recovery after the unknown slash completed",
        async () => (await lastSeen()) > completedAtRegistration
      );
      const receipt = await latest(id);
      const thread = await getThread(id);
      requireCondition(
        receipt.write_receipt === "written" && !!receipt.written_at,
        "the completed unknown slash lost its native written receipt"
      );
      requireCondition(
        !receipt.reply_id && thread.replies.length === 0,
        "the completed unknown slash acquired a false interruption reply"
      );
      const native = counts(token);
      requireCondition(
        native.users === 1 && native.cards === 0,
        "the unknown slash prompt did not remain exactly one native user row"
      );
      emit({
        kind: "scenario-complete",
        host,
        scenario: "slash-prompt",
        id,
        mode,
        ...native,
        receipt,
      });
    }
    if (host === "cc" && mode === "head") {
      const token = `recovery-rename-${crypto.randomUUID()}`;
      const id = await send(`/rename ${token}`);
      await waitFor(
        "Claude's actual /rename reply to commit",
        async () => !!(await latest(id)).reply_id
      );
      const thread = await getThread(id);
      const reply = thread.replies.find(
        (row) => row.author.kind === "session" && row.author.id === session
      );
      if (reply === undefined)
        throw new Error("the /rename reply is not from its addressed session");
      await page.getByText(reply.body, { exact: true }).waitFor();
      const metadata = {
        native: counts(token),
        replyReportsNoOutput: reply.body === "/rename ran in this session and printed nothing.",
        replyReportsNotRun: reply.body.includes("was not run:"),
      };
      emit({
        kind: "command-reply-live",
        host,
        session,
        id,
        ...metadata,
        receipt: await latest(id),
      });
      await stopGroup(current, "SIGKILL");
      await waitFor("the listener to declare the /rename host gone", gone);
      await page.reload();
      await page.getByText(reply.body, { exact: true }).waitFor();
      const after = await getThread(id);
      requireCondition(
        after.replies.some((row) => row.id === reply.id) &&
          (await latest(id)).reply_id === reply.id,
        "the stored /rename reply disappeared after host death"
      );
      requireCondition(
        (await page
          .locator(`[data-message-id="dispatch:${id}"]`)
          .getByText(/Not delivered:/)
          .count()) === 0,
        "the answered /rename command became not delivered"
      );
      await page.screenshot({ path: join(evidence, "screenshots", `cc-${id}-command-gone.png`) });
      emit({
        kind: "scenario-complete",
        host,
        scenario: "command-with-reply",
        id,
        ...metadata,
        receipt: await latest(id),
      });
    }
    if (host === "cc" && selection === "command-completion") continue;
    if (host === "pi" && mode !== "baseline") {
      const nativeUsers = () =>
        transcriptFiles().reduce(
          (total, file) =>
            total +
            readFileSync(file, "utf8")
              .split("\n")
              .slice(0, -1)
              .filter((line) => {
                const row = JSON.parse(line);
                return row.type === "message" && row.message?.role === "user";
              }).length,
          0
        );
      const before = nativeUsers();
      const id = await send("/whoami");
      await waitFor("Pi's durable completion of the actual /whoami command", () =>
        transcriptFiles().some((file) =>
          readFileSync(file, "utf8")
            .split("\n")
            .slice(0, -1)
            .some((line) => {
              const row = JSON.parse(line);
              return (
                row.type === "custom" &&
                row.customType === "envoy-dispatch-command-receipt" &&
                row.data?.session_id === session &&
                row.data?.message_id === id &&
                row.data?.state === "answered"
              );
            })
        )
      );
      const completedAtRegistration = await lastSeen();
      await waitFor(
        "a real heartbeat after /whoami completed",
        async () => (await lastSeen()) > completedAtRegistration
      );
      await waitFor("the command's settled native consumer", () => drained(session));
      const notice = page
        .locator(`[data-message-id="dispatch:${id}"]`)
        .getByTestId("agent-delivery-notice");
      const delivered = async () =>
        (await notice.filter({ hasText: "Delivered to the session's conversation." }).count()) ===
        1;
      const unchanged = async () => {
        const receipt = await latest(id);
        const thread = await getThread(id);
        requireCondition(
          nativeUsers() === before && counts(id).users === 0 && counts(id).cards === 0,
          "/whoami fabricated a native user row or card"
        );
        requireCondition(
          !receipt.reply_id && thread.replies.length === 0,
          "/whoami fabricated a reply"
        );
        return receipt;
      };
      // The receipt-aware negative control must record its live outcome and its expiry before
      // failing the same delivered assertion. It must not wait forever for a receipt it omits.
      if (mode === "head") {
        await waitFor(
          "the successful silent command's positive receipt",
          async () => (await latest(id)).write_receipt === "written"
        );
        await waitFor("the silent command's delivered live-view notice", delivered);
      }
      emit({
        kind: "silent-command-live",
        host,
        session,
        id,
        mode,
        nativeUserRowsAdded: nativeUsers() - before,
        delivered: await delivered(),
        receipt: await unchanged(),
      });
      await page.screenshot({ path: join(evidence, "screenshots", `pi-${id}-silent-live.png`) });
      await stopGroup(current, "SIGKILL");
      await waitFor("the listener to declare the silent command's host gone", gone);
      if (mode === "receipt-baseline")
        await waitFor(
          "the previous receipt-aware head to mark /whoami unconfirmed",
          async () => (await latest(id)).write_receipt === "unconfirmed"
        );
      await page.reload();
      await page.getByTestId("agent-composer").waitFor();
      if (mode === "head")
        await waitFor("the silent command to stay delivered after death", delivered);
      else
        await notice
          .filter({ hasText: /Not delivered:.*may still arrive if the session resumes/s })
          .waitFor();
      const receipt = await unchanged();
      emit({
        kind: "silent-command-gone",
        host,
        session,
        id,
        mode,
        listenerState: "gone",
        nativeUserRowsAdded: nativeUsers() - before,
        delivered: await delivered(),
        receipt,
      });
      await page.screenshot({ path: join(evidence, "screenshots", `pi-${id}-silent-gone.png`) });
      requireCondition(
        receipt.write_receipt === "written" && !!receipt.written_at && (await delivered()),
        `silent command did not stay delivered after host death (${mode})`
      );
      emit({ kind: "scenario-complete", host, scenario: "silent-command", id, mode });
    }
    if (selection !== "all") continue;
    for (const scenario of [
      "accept-never",
      "slash-never",
      "before-bound",
      "after-bound",
    ] as const) {
      if (!alive(current)) await start(false);
      await open();
      const token = `recovery-${crypto.randomUUID()}`;
      // Unknown Pi slash text is a prompt. /record has only a terminal handler at the host pin.
      let body = `${token}. Reply ok.`;
      if (scenario === "slash-never") body = host === "pi" ? "/record" : `/unknown-${token}`;
      const held = arm(scenario === "slash-never" ? "reply" : "accept");
      const id = await send(body);
      await waitFor("the actual accept or refusal HTTP request", () => held.id === id);
      // Pi tags the native row with the stored message ID. Claude keeps the synthetic body token.
      const refusedToken = host === "pi" ? id : token;
      if (scenario === "slash-never") await requireUnwrittenRefusal(id, refusedToken);
      await stopGroup(current, scenario === "slash-never" ? "SIGKILL" : "SIGTERM");
      held.release.resolve();
      await waitFor(
        "the held acceptance to commit after process death",
        async () => (await latest(id)).accepted_as === "user_turn"
      );
      if (scenario === "slash-never")
        emit({
          kind: "slash-refusal-unwritten",
          host,
          id,
          ...(await requireUnwrittenRefusal(id, refusedToken)),
        });
      if (scenario === "before-bound" && mode === "head") {
        await page.evaluate((messageId) => {
          const state = window as Window & {
            recoveryExpired?: boolean;
            recoveryObserver?: MutationObserver;
          };
          state.recoveryExpired = false;
          state.recoveryObserver = new MutationObserver(() => {
            const row = document.querySelector(`[data-message-id="dispatch:${messageId}"]`);
            if (row?.textContent?.includes("Not delivered:")) state.recoveryExpired = true;
          });
          state.recoveryObserver.observe(document.body, {
            childList: true,
            subtree: true,
            characterData: true,
          });
        }, id);
        try {
          await start(true);
          await once(id, token);
          const sawExpired = await page.evaluate(
            () => (window as Window & { recoveryExpired?: boolean }).recoveryExpired
          );
          requireCondition(!sawExpired, "resume before the bound showed not-delivered");
        } finally {
          await page.evaluate(() =>
            (
              window as Window & { recoveryObserver?: MutationObserver }
            ).recoveryObserver?.disconnect()
          );
        }
      } else {
        await expire(id);
        if (scenario === "after-bound" && mode === "head") {
          await start(true);
          await once(id, token);
          await waitFor(
            "the late native write to replace the live-view warning",
            async () =>
              (await page
                .locator(`[data-message-id="dispatch:${id}"]`)
                .getByText(/Not delivered:/)
                .count()) === 0
          );
        } else if (scenario === "accept-never" && mode === "head") {
          const old = session;
          await start(false);
          requireCondition(session !== old, "resend must target a genuinely new session");
          await open();
          const resent = await send(body);
          requireCondition(resent !== id, "a new Send must create a new stored message");
          await once(resent, token);
        }
      }
      emit({ kind: "scenario-complete", host, scenario, id, mode });
      // Never-resume cases stay stopped. Later cases start a different session, not that session.
      if (alive(current)) await stopGroup(current, "SIGTERM");
    }
  }
  await nats.close();
  closeBus = undefined;
  await context.close();
  context = undefined;
  if (selection !== "all") {
    emit({ kind: "selected-scenario-passed", mode, scenario: selection, evidence });
  } else {
    // The head's Codex death test uses the real router child, registered Dispatch handlers and
    // an isolated PostgreSQL fixture. The pre-fix archive needs a compatible test, not a zero-row run.
    const source = mode === "baseline" ? join(stack, `tree-${baseline.slice(0, 12)}`) : root;
    if (mode === "baseline") {
      writeFileSync(
        join(source, "packages/envoy/internal/dispatch/api/session_recovery_baseline_test.go"),
        readFileSync(join(root, "scripts/e2e/lib/session_recovery_baseline_test.go"))
      );
    }
    const testName =
      mode === "head"
        ? "TestCodexSlashProcessDeathExpiresAndRecoversItsRefusal"
        : "TestBaselineCodexSlashProcessDeathStaysAcceptedWithoutWord";
    const codex = Bun.spawn(
      [
        "bash",
        "-c",
        'cd -- "$LEGION_WORKSPACE" && cd -- "$RECOVERY_SOURCE/packages/envoy" && exec go test ./internal/dispatch/api -run "^$RECOVERY_TEST$" -count=1 -timeout=180s -v',
      ],
      {
        cwd: root,
        env: {
          ...process.env,
          LEGION_WORKSPACE: root,
          DISPATCH_TEST_DATABASE_URL: process.env.LEGION_TEST_PG_DSN,
          RECOVERY_SOURCE: source,
          RECOVERY_TEST: testName,
          RECOVERY_BASELINE_SOURCE: source,
          RECOVERY_BASELINE_CODEX_DRIVER: join(
            root,
            "scripts/e2e/lib/session-recovery-baseline-codex.ts"
          ),
          GOMAXPROCS: "1",
          GOGC: "40",
          GOMEMLIMIT: "768MiB",
          GOFLAGS: "-p=1",
          GOCACHE: process.env.GOCACHE ?? join(evidence, "cache/go-build"),
          GOMODCACHE: process.env.GOMODCACHE ?? join(evidence, "cache/go-mod"),
        },
        stdout: Bun.file(join(evidence, "codex.log")),
        stderr: Bun.file(join(evidence, "codex-stderr.log")),
      }
    );
    requireCondition((await codex.exited) === 0, `real Codex proof failed; evidence ${evidence}`);
    requireCondition(
      readFileSync(join(evidence, "codex.log"), "utf8").includes(`--- PASS: ${testName}`),
      "the Codex check selected no test or did not pass"
    );
    emit({ kind: "all-scenarios-passed", mode, codex: testName, evidence });
  }
} catch (error) {
  failures.push(error);
} finally {
  const cleanup = async (close: () => unknown) => {
    try {
      await close();
    } catch (error) {
      failures.push(error);
    }
  };
  for (const held of holds) held.release.resolve();
  for (const hold of modelHolds.values()) hold.resolve();
  // A failed close must not skip the harness's service/database teardown or hide the proof error.
  await cleanup(() => context?.close());
  for (const owned of ownedProcesses.values()) await cleanup(() => stopGroup(owned, "SIGKILL"));
  for (const descriptor of inputs) await cleanup(() => closeSync(descriptor));
  for (const [path, original] of originals)
    await cleanup(() => writeFileSync(path, original, { mode: 0o600 }));
  await cleanup(() => closeBus?.());
  await cleanup(async () => {
    if (harness.exitCode === null) await stopGroup(harnessProcess, "SIGTERM");
    await harness.exited;
  });
  await cleanup(() => proxy.stop(true));
  await cleanup(() => model.stop(true));
  await cleanup(() => emit({ kind: "evidence", path: evidence }));
  await cleanup(() => closeSync(events));
}
if (failures.length === 1) throw failures[0];
if (failures.length > 1)
  throw new AggregateError(failures, "Native Send proof or cleanup failed", { cause: failures[0] });
