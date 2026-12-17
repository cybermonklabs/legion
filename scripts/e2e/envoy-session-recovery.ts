// Manual real-stack proof. Only the model and HTTP fault boundaries are fixtures.
// Neither requests, credentials, process environments nor transcript text are printed.
import {
  closeSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  openSync,
  readFileSync,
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
import { completeLines } from "../../packages/test-fixtures/src/transcript-lines";
import { until as waitFor } from "../../packages/test-fixtures/src/wait";
import { jetStreamErrorCode, sessionConsumerDrained } from "./lib/session-recovery-bus";
import { claudeRecovery } from "./lib/session-recovery-cc";
import {
  CODEX_RECOVERY_CASES,
  codexAdmission,
  codexRecovery,
  type ServedCodex,
} from "./lib/session-recovery-codex";
import {
  codexSharedDelivered,
  codexSharedRecovery,
  codexSharedRefused,
  type ServedSharedCodex,
  SHARED_CODEX_RECOVERY_CASES,
  type SharedCodexEnded,
  type SharedCodexHost,
  type SharedCodexRecoveryCase,
  type SharedCodexResumed,
} from "./lib/session-recovery-codex-shared";
import {
  type AnswerHold,
  type AnswerRelease,
  type Attempt,
  alive,
  type Gate,
  type HttpObservation,
  hostProof,
  type OwnedProcess,
  processStart,
  RECOVERY_WINDOWS,
  type RecoveryWindow,
  type Release,
  recoveryWindows,
  requireCondition,
  type SessionProcess,
  type Stored,
  sessionProcess,
} from "./lib/session-recovery-host";
import { piRecovery } from "./lib/session-recovery-pi";
import { stopOpenAccept } from "./lib/session-recovery-stop";

const selections = [
  "all",
  "silent-command",
  "command-completion",
  "open-accept-recovery",
  "stop-open-accept",
  "codex-admission",
  "codex-recovery",
  "codex-shared",
  "codex-shared-recovery-slash",
  "codex-shared-control-a",
  "codex-shared-control-b",
] as const;
const [selection = "all", ...extra] = process.argv.slice(2);
if (!(selections as readonly string[]).includes(selection) || extra.length > 0)
  throw new Error(`usage: bun scripts/e2e/envoy-session-recovery.ts [${selections.join("|")}]`);
// Claude Code's and Oh My Pi's own scenarios (`claudeRecovery`, `piRecovery`).
const runsHostScenarios = ["all", "silent-command", "command-completion"].includes(selection);
// The death and resume windows of both hosts: all of them, or the open-accept-recovery step's
// `slash-never` alone.
const hostWindows =
  (
    { all: RECOVERY_WINDOWS, "open-accept-recovery": ["slash-never"] } as Record<
      string,
      readonly RecoveryWindow[]
    >
  )[selection] ?? [];
// The stop-open-accept step on both hosts.
const runsStop = selection === "all" || selection === "stop-open-accept";
const runsHosts = runsHostScenarios || hostWindows.length > 0 || runsStop;
const runsCodexAdmission = selection === "all" || selection === "codex-admission";
const codexRecoveryCases =
  selection === "open-accept-recovery"
    ? (["recovery-slash"] as const)
    : selection === "all" || selection === "codex-recovery"
      ? CODEX_RECOVERY_CASES
      : [];
// The shared-app-server cases a selection runs, each on a served fixture of its own. The negative
// controls run alone, never in `all`.
type SharedCodexCase =
  | "trusted"
  | "untrusted"
  | "control-a"
  | "control-b"
  | SharedCodexRecoveryCase;
const sharedCodexCases =
  (
    {
      all: ["trusted", "untrusted", ...SHARED_CODEX_RECOVERY_CASES],
      "open-accept-recovery": ["slash-never", "recovery-slash"],
      "codex-shared": ["trusted", "untrusted", ...SHARED_CODEX_RECOVERY_CASES],
      "codex-shared-recovery-slash": ["recovery-slash"],
      "codex-shared-control-a": ["control-a"],
      "codex-shared-control-b": ["control-b"],
    } as Record<string, readonly SharedCodexCase[]>
  )[selection] ?? [];
// The arguments of `packages/claude-envoy/tests/codex-shared-admission.ts` for each case. Every
// case of the app server's end starts on a trusted thread.
const sharedCodexFixture: Record<SharedCodexCase, readonly string[]> = {
  trusted: ["trusted"],
  untrusted: ["untrusted"],
  "control-a": ["control"],
  "control-b": ["untrusted", "--force-ready"],
  "accept-never": ["trusted"],
  "before-bound": ["trusted"],
  "slash-never": ["trusted"],
  "recovery-slash": ["trusted"],
  "recovery-untrusted": ["trusted"],
};
const codexExecutable = process.env.LEGION_TEST_CODEX;
if (runsCodexAdmission && (!codexExecutable?.startsWith("/") || !existsSync(codexExecutable)))
  throw new Error("LEGION_TEST_CODEX must name the published absolute Codex 0.154.0 executable");
const codexSharedExecutable = process.env.LEGION_TEST_CODEX_SHARED_BINARY;
if (
  sharedCodexCases.length > 0 &&
  (!codexSharedExecutable?.startsWith("/") || !existsSync(codexSharedExecutable))
)
  throw new Error(
    "LEGION_TEST_CODEX_SHARED_BINARY must name the published absolute Codex 0.173.0 executable"
  );
const root = resolve(import.meta.dir, "../..");
const temporary = process.env.TMPDIR;
if (!temporary || !process.env.LEGION_TEST_PG_DSN)
  throw new Error("TMPDIR and the pod's LEGION_TEST_PG_DSN are required");
const omp = process.env.SESSION_DELIVERY_OMP ?? "/opt/omp/bin/omp";
if (!omp.startsWith("/") || !existsSync(omp))
  throw new Error("SESSION_DELIVERY_OMP must name the real absolute Oh My Pi executable");
// One guard for the complete manual proof; the receipt deadline remains the server's setting.
process.env.LEGION_PROOF_DEADLINE_MS ??= String(Date.now() + 60 * 60_000);
// Short: the stack binds Unix sockets several directories below this one, and a socket path
// longer than 107 bytes cannot bind.
const evidence = mkdtempSync(join(temporary, "sr-"));
const events = openSync(join(evidence, "proof.jsonl"), "a", 0o600);
const emit = (record: object) => {
  const line = `${JSON.stringify({ at: Date.now(), ...record })}\n`;
  writeSync(events, line);
  process.stdout.write(line);
};
const recordProcess = (pid: number): OwnedProcess => {
  const start = processStart(pid);
  if (!start) throw new Error(`owned process ${pid} exited before its start was recorded`);
  return { pid, start };
};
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
  if ((await stopped.exited) !== 0)
    throw new Error(`recorded process signal failed for PID ${owned.pid} start ${owned.start}`);
  await waitFor(`the actual session process ${owned.pid} to exit`, () => !alive(owned));
  emit({ kind: "process-ended", pid: owned.pid, start: owned.start, signal });
};
const modelHolds = new Map<string, Release>();
const ownedProcesses = new Map<number, OwnedProcess>();
const holds = new Set<Gate>();
const answerHolds = new Set<AnswerHold>();
const inputs: number[] = [];
const originals = new Map<string, string>();
const failures: unknown[] = [];
const fixtureClosers = new Set<() => Promise<void>>();
let context: BrowserContext | undefined;
let closeBus: (() => Promise<void>) | undefined;
let stopModel: (() => Promise<void>) | undefined;
let stopProxy: (() => Promise<void>) | undefined;
let stopHarness: (() => Promise<void>) | undefined;

try {
  emit({ kind: "starting", selection, evidence });
  const stack = join(evidence, "stack");
  mkdirSync(stack);
  for (const directory of ["model-events", "cache", "screenshots"])
    mkdirSync(join(evidence, directory));
  // A content block of a Messages request or of the stand-in's answer.
  type Block = { type: string; text?: string; name?: string; input?: Record<string, unknown> };
  type Message = { role: string; content: string | Block[] };
  // A tool a Messages request offers, with the fields of its input.
  type Tool = { name: string; input_schema?: { properties?: Record<string, unknown> } };
  // One streamed answer of `blocks` under the model the request named. A tool call stops the
  // message for tool_use, so the host runs the tool and sends its result in its next request.
  const answer = (model: unknown, blocks: readonly Block[]) => {
    const id = `msg_${crypto.randomUUID()}`;
    const events: ({ type: string } & Record<string, unknown>)[] = [
      {
        type: "message_start",
        message: {
          id,
          type: "message",
          role: "assistant",
          model,
          content: [],
          stop_reason: null,
          stop_sequence: null,
          usage: { input_tokens: 5, output_tokens: 1 },
        },
      },
    ];
    for (const [index, block] of blocks.entries()) {
      const call = block.type === "tool_use";
      events.push(
        {
          type: "content_block_start",
          index,
          content_block: call
            ? { type: "tool_use", id: `toolu_${id}_${index}`, name: block.name, input: {} }
            : { type: "text", text: "" },
        },
        {
          type: "content_block_delta",
          index,
          delta: call
            ? { type: "input_json_delta", partial_json: JSON.stringify(block.input) }
            : { type: "text_delta", text: block.text },
        },
        { type: "content_block_stop", index }
      );
    }
    events.push(
      {
        type: "message_delta",
        delta: {
          stop_reason: blocks.some((block) => block.type === "tool_use") ? "tool_use" : "end_turn",
          stop_sequence: null,
        },
        usage: { output_tokens: 1 },
      },
      { type: "message_stop" }
    );
    return new Response(
      events.map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`).join(""),
      { headers: { "Content-Type": "text/event-stream" } }
    );
  };
  // The stack's setup prompt (`setup_prompt` in envoy-session-delivery.sh): the subscription tool
  // and its topics, then the role tool and its role.
  const setupPrompt =
    /Call (\w+) with topics (\[[^\n]*?\])\. Then call (\w+) with role "([^"]+)"\./;
  // The stand-in's next step of the setup turn, as a model takes it: the subscription call, then
  // the role call, then "ok". Oh My Pi may offer a tool under its name with a leading "_", and maps
  // a call back by the name it offered. Claude Code may offer its MCP tools only as deferred, and a
  // call of a deferred tool before ToolSearch loads its schema fails, so a tool the request does
  // not offer is searched for first, once.
  const setupStep = (
    tools: readonly Tool[],
    messages: readonly Message[],
    [, subscribe, topics, roleSet, role]: RegExpExecArray
  ): Block[] => {
    const bare = (name = "") => name.replace(/^_+/, "");
    const calls = messages.flatMap((message) =>
      message.role === "assistant" && Array.isArray(message.content)
        ? message.content.filter((block) => block.type === "tool_use")
        : []
    );
    const step = [
      { tool: subscribe, input: { topics: JSON.parse(topics) } },
      { tool: roleSet, input: { role } },
    ].find(({ tool }) => !calls.some((call) => bare(call.name) === tool));
    if (step === undefined) return [{ type: "text", text: "ok" }];
    const offered = tools.find((tool) => bare(tool.name) === step.tool);
    if (offered !== undefined)
      return [
        {
          type: "tool_use",
          name: offered.name,
          // Every Oh My Pi tool takes a one-line intent beside its own fields.
          input:
            offered.input_schema?.properties?.i === undefined
              ? step.input
              : { i: "Following the run's setup", ...step.input },
        },
      ];
    const query = `select:${step.tool}`;
    const searchable = tools.some((tool) => tool.name === "ToolSearch");
    if (
      searchable &&
      !calls.some((call) => call.name === "ToolSearch" && call.input?.query === query)
    )
      return [{ type: "tool_use", name: "ToolSearch", input: { query } }];
    // A request that offers neither the tool nor ToolSearch is another of the host's own requests
    // over the conversation. After a search that left the tool unoffered, the setup turn ends
    // here, and the stack's wait for the subscription fails.
    if (searchable)
      emit({
        kind: "model-setup-refused",
        tool: step.tool,
        offered: tools.map(({ name }) => name),
      });
    return [{ type: "text", text: "ok" }];
  };
  // The model of every host session: a stand-in, which reads no key and logs no request.
  const model = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    idleTimeout: 0,
    async fetch(request) {
      const url = new URL(request.url);
      if (url.pathname === "/v1/messages/count_tokens") return Response.json({ input_tokens: 5 });
      if (url.pathname !== "/v1/messages") return new Response(null, { status: 404 });
      const parsed = JSON.parse((await request.text()) || "{}");
      const messages = ownMessages(parsed) as Message[];
      let input = "";
      for (let i = messages.length - 1; i >= 0; i--) {
        const message = messages[i];
        if (message === undefined || message.role !== "user") continue;
        if (typeof message.content === "string") {
          input = message.content;
          break;
        }
        if (message.content.some((block) => block.type === "tool_result")) continue;
        input = message.content
          .filter((block) => block.type === "text")
          .map((block) => block.text ?? "")
          .join("\n");
        if (input) break;
      }
      const setup = setupPrompt.exec(input);
      if (setup)
        return answer(
          parsed.model,
          setupStep(Array.isArray(parsed.tools) ? parsed.tools : [], messages, setup)
        );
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
      return answer(parsed.model, [{ type: "text", text: "ok" }]);
    },
  });
  stopModel = () => model.stop(true);
  // Drop only --no-ui, not a host/plugin argument; bake the real executable into isolated_exec.
  const wrapper = join(evidence, "omp-ui");
  writeFileSync(
    wrapper,
    `#!/usr/bin/env bash\nargs=()\nfor arg in "$@"; do [[ "$arg" == --no-ui ]] || args+=("$arg"); done\nexec '${omp.replaceAll("'", "'\\''")}' "\${args[@]}"\n`,
    { mode: 0o700 }
  );
  // Claude Code keeps none of an MCP server's stderr once it has connected, so each Claude Code
  // process this driver starts runs its channel through this wrapper, which appends the channel's
  // stderr to a file of its pid: the channel's lines of the open-accept-recovery and
  // stop-open-accept steps are read there.
  const channelStderr = join(evidence, "channel-stderr");
  mkdirSync(channelStderr);
  const channelWrapper = join(evidence, "channel-stderr.sh");
  writeFileSync(
    channelWrapper,
    `#!/usr/bin/env bash\nexec "$@" 2>>'${channelStderr.replaceAll("'", "'\\''")}'/"$$.log"\n`,
    { mode: 0o700 }
  );
  // The run's heartbeat, which the stack's sessions beat at and the recovery windows wait in.
  const heartbeatMs = 1000;
  // The run's gone horizon: a session that sent no heartbeat for this long reads gone, and Dispatch
  // expires an accepted Send of it that has no native write once its due time has passed.
  const goneHorizonMs = 30_000;
  // The run's bound for an outcome a person waits for. Dispatch expires a Send at its first due
  // check after the session reads gone, one horizon after its last heartbeat; twice the horizon
  // leaves room for the checks' pace.
  const boundMs = 2 * goneHorizonMs;
  // The stack refuses to start without a model key file, and hands its sessions the key it holds.
  // Their only model is the stand-in, which reads none, so the file holds a placeholder.
  const modelKey = join(evidence, "model-key");
  writeFileSync(modelKey, "stand-in\n", { mode: 0o600 });
  const harness = Bun.spawn(
    [
      "setsid",
      "bash",
      "-c",
      'cd -- "$LEGION_WORKSPACE" && exec bash scripts/e2e/envoy-session-delivery.sh --serve',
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
        SESSION_DELIVERY_HEARTBEAT_MS: String(heartbeatMs),
        SESSION_DELIVERY_LIVE_WINDOW: "10s",
        SESSION_DELIVERY_GONE_HORIZON: `${goneHorizonMs / 1000}s`,
        SESSION_DELIVERY_REAP_INTERVAL: "1s",
        SESSION_DELIVERY_MODEL_KEY_FILE: modelKey,
        ANTHROPIC_BASE_URL: model.url.origin,
      },
      stdout: Bun.file(join(evidence, "stack.log")),
      stderr: Bun.file(join(evidence, "stack-stderr.log")),
    }
  );
  const harnessProcess = recordProcess(harness.pid);
  stopHarness = async () => {
    if (harness.exitCode === null) await stopGroup(harnessProcess, "SIGTERM");
    await harness.exited;
  };
  emit({ kind: "process-owned", role: "stack", ...harnessProcess });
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
  // Capture only this rig's real processes. Their environments are never logged.
  const processFor = (owned: OwnedProcess, host: "pi" | "cc") => sessionProcess(owned, host, stack);
  let gate: Gate | undefined;
  let answerHold: AnswerHold | undefined;
  const wire: HttpObservation[] = [];
  const observe = (row: HttpObservation) => {
    wire.push(row);
    writeFileSync(join(evidence, "http.json"), JSON.stringify(wire));
  };
  // The delivery routes the proxy records: an attempt's accept and a reply, /api/v1 routes, and
  // the attempt's recovery and write receipt, /api/v2 rows, each by its version and last segment.
  const deliveryRoute =
    /^\/api\/(v1|v2)\/messages\/([0-9a-f-]{36})\/(?:deliveries\/(\d+)\/(accept|recover|write-receipts)|(reply))$/;
  const deliveryKinds: Readonly<Record<string, HttpObservation["kind"] | undefined>> = {
    "v1 accept": "accept",
    "v2 recover": "recover",
    "v2 write-receipts": "written",
    "v1 reply": "reply",
  };
  const proxy = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    idleTimeout: 0,
    async fetch(request) {
      const url = new URL(request.url);
      const body =
        request.method === "GET" || request.method === "HEAD" ? undefined : await request.text();
      const match = deliveryRoute.exec(url.pathname);
      const kind =
        match === null ? undefined : deliveryKinds[`${match[1]} ${match[4] ?? match[5]}`];
      const receipt = url.searchParams.get("write_receipt");
      // A reply's path names no attempt.
      const id = match?.[2];
      const route =
        match !== null && kind !== undefined && id !== undefined
          ? {
              kind,
              id,
              receipt,
              ...(match[3] === undefined ? {} : { attempt: Number(match[3]) }),
            }
          : null;
      // A gate or a hold takes a reply, or the Send's own request of an attempt: one that asks
      // for a write receipt, or one that asks for none, as an older plugin's does.
      const holdable =
        route !== null &&
        request.method === "POST" &&
        (kind === "reply" || receipt === null || receipt === "required");
      // A reply's request names the command outcome it reports in its body, which goes on to
      // Dispatch unchanged.
      let commandOutcome: unknown;
      if (route?.kind === "reply" && body !== undefined) {
        try {
          commandOutcome = JSON.parse(body)?.command_outcome;
        } catch {
          // A body that is not JSON names no outcome.
        }
      }
      if (route && request.method === "POST")
        observe({
          at: Date.now(),
          phase: "request",
          ...route,
          ...(typeof commandOutcome === "string" ? { command_outcome: commandOutcome } : {}),
        });
      if (route && holdable && gate?.kind === route.kind) {
        const held = gate;
        gate = undefined;
        held.id = route.id;
        emit({ kind: "http-held", boundary: kind, id: route.id });
        await held.release.promise;
        if (held.drop) {
          observe({ at: Date.now(), phase: "dropped", ...route });
          return new Response(null, { status: 503 });
        }
      }
      const answer = await fetch(new URL(url.pathname + url.search, dispatch), {
        method: request.method,
        headers: request.headers,
        ...(body === undefined ? {} : { body }),
      });
      // Dispatch answers a refusal with {code, error}; the record keeps the code alone.
      const refusal = match && !answer.ok ? await answer.text() : undefined;
      if (route) {
        let code: unknown;
        try {
          code = refusal === undefined ? undefined : JSON.parse(refusal).code;
        } catch {
          // A body that is not JSON, such as a router's own error page, names no code.
        }
        observe({
          at: Date.now(),
          phase: "response",
          ...route,
          status: answer.status,
          ...(typeof code === "string" ? { code } : {}),
        });
      }
      const headers = new Headers(answer.headers);
      for (const name of ["content-encoding", "content-length", "transfer-encoding"])
        headers.delete(name);
      if (route && holdable && answerHold?.kind === route.kind) {
        const held = answerHold;
        answerHold = undefined;
        // Read whole now: Dispatch's side of the exchange ends while the host waits.
        const payload = refusal ?? (await answer.arrayBuffer());
        held.id = route.id;
        if (route.attempt !== undefined) held.attempt = route.attempt;
        held.status = answer.status;
        held.heldAt = Date.now();
        emit({ kind: "http-answer-held", boundary: kind, id: route.id, status: answer.status });
        const how = await held.release.promise;
        const status = how === "fail" ? 503 : answer.status;
        observe({ at: Date.now(), phase: "released", ...route, status });
        return how === "fail"
          ? new Response(null, { status })
          : new Response(payload, { status, headers });
      }
      return new Response(refusal ?? answer.body, { status: answer.status, headers });
    },
  });
  stopProxy = () => proxy.stop(true);
  const arm = (kind: Gate["kind"], drop = kind === "reply") => {
    if (gate) throw new Error("an HTTP gate is already armed");
    gate = { kind, drop, release: Promise.withResolvers<void>() };
    holds.add(gate);
    return gate;
  };
  // Beside the request gate: a scenario may hold a reply's request and an accept's answer at once.
  const holdAnswer = (kind: AnswerHold["kind"]) => {
    if (answerHold) throw new Error("an answer hold is already armed");
    answerHold = { kind, release: Promise.withResolvers<AnswerRelease>() };
    answerHolds.add(answerHold);
    return answerHold;
  };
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
  // Every Claude Code process this driver starts reads this MCP configuration (the argument
  // `processFor` checks), whose channel then runs through `channelWrapper`.
  const mcpPath = join(stack, "sessions/cc/config/mcp.json");
  const mcpText = readFileSync(mcpPath, "utf8");
  originals.set(mcpPath, mcpText);
  const mcp = JSON.parse(mcpText);
  const channel = mcp.mcpServers.legion;
  writeFileSync(
    `${mcpPath}.recovery`,
    JSON.stringify({
      ...mcp,
      mcpServers: {
        ...mcp.mcpServers,
        legion: { ...channel, command: channelWrapper, args: [channel.command, ...channel.args] },
      },
    }),
    { mode: 0o600 }
  );
  renameSync(`${mcpPath}.recovery`, mcpPath);
  const require = createRequire(join(root, "packages/dispatch/package.json"));
  const { chromium } = require("@playwright/test") as { chromium: BrowserType };
  const { connect } = require("nats");
  const nats = await connect({ servers: configs.pi.envoy.natsUrls });
  closeBus = nats.close.bind(nats);
  const manager = await nats.jetstreamManager();
  const drained = (session: string) => sessionConsumerDrained(manager.consumers, session);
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
    selection,
    evidence,
    dispatch,
    listener: configs.pi.envoy.url,
    config: configPaths.pi,
    cdp: `http://127.0.0.1:${debugPort}`,
    sessions: { pi: manifest.pi.session, cc: manifest.cc.session },
  });
  let generation = 0;
  const launch = (initial: SessionProcess, argv: string[], host: "pi" | "cc") => {
    const directory = join(evidence, `process-${host}-${++generation}`);
    mkdirSync(directory);
    const input = join(directory, "stdin");
    requireCondition(Bun.spawnSync(["mkfifo", input]).exitCode === 0, "mkfifo failed");
    const descriptor = openSync(input, "r+");
    inputs.push(descriptor);
    const output = join(directory, "rpc.log");
    const child = Bun.spawn(["setsid", ...argv], {
      cwd: initial.cwd,
      env: initial.env,
      stdin: descriptor,
      stdout: Bun.file(output),
      stderr: Bun.file(join(directory, "stderr.log")),
    });
    const owned = recordProcess(child.pid);
    ownedProcesses.set(owned.pid, owned);
    emit({ kind: "process-owned", host, ...owned });
    return { owned, input, output };
  };
  const surface = { evidence, dispatch, page, emit, latest, getThread, alive, drained };
  // The model fixture's held steps, which a prompt naming `hold-evidence-<marker>` takes.
  const modelSteps = {
    held: (marker: string) => modelHolds.has(marker),
    release: (marker: string) => modelHolds.get(marker)?.resolve(),
  };
  if (runsHosts) {
    const hosts = selection === "silent-command" ? (["pi"] as const) : (["cc", "pi"] as const);
    for (const host of hosts) {
      const proof = hostProof({
        ...surface,
        host,
        stack,
        initial: initialProcesses[host],
        session: manifest[host].session,
        listener: configs[host].envoy.url,
        arm,
        holdAnswer,
        channelStderr,
        stopGroup,
        capture: processFor,
        launch,
      });
      if (runsHostScenarios) {
        if (host === "cc") await claudeRecovery(proof, selection, modelSteps);
        else await piRecovery(proof, selection);
      }
      if (hostWindows.length > 0) await recoveryWindows(proof, wire, heartbeatMs, hostWindows);
      if (runsStop) await stopOpenAccept(proof, wire, modelSteps, heartbeatMs, boundMs);
    }
  }
  // Package this checkout's Codex plugin once for every Codex fixture, copying the same bundles
  // the served stack already built for Claude Code rather than bundling them again.
  let codexPlugin: string | undefined;
  const buildCodexPlugin = async (): Promise<string> => {
    if (codexPlugin !== undefined) return codexPlugin;
    const plugin = join(evidence, "codex-plugin");
    const build = Bun.spawn(
      [
        "setsid",
        process.execPath,
        join(root, "packages/claude-envoy/scripts/build.ts"),
        "--codex-out",
        plugin,
        "--dist",
        join(stack, "claude-envoy/dist"),
      ],
      {
        cwd: root,
        env: process.env,
        stdout: Bun.file(join(evidence, "codex-build.log")),
        stderr: Bun.file(join(evidence, "codex-build-stderr.log")),
      }
    );
    const owned = recordProcess(build.pid);
    ownedProcesses.set(owned.pid, owned);
    emit({ kind: "process-owned", role: "codex-build", ...owned });
    requireCondition(
      (await build.exited) === 0,
      `current-head Codex plugin build failed; evidence ${evidence}`
    );
    codexPlugin = plugin;
    return plugin;
  };
  // Starts the served Codex fixture `script` with `args`, its records in `<name>.jsonl`, and waits
  // for its record of kind `ready`. The fixture alone owns its native host, terminal and model,
  // including on setup failure, until its stdin closes; `input` writes one line to that stdin.
  const servedFixture = async <Ready>(
    name: string,
    script: string,
    args: readonly string[],
    ready: string
  ) => {
    const output = join(evidence, `${name}.jsonl`);
    const fixture = Bun.spawn(["setsid", process.execPath, join(root, script), ...args], {
      cwd: root,
      env: {
        ...process.env,
        LEGION_TEST_CODEX_PLUGIN: await buildCodexPlugin(),
        LEGION_TEST_ENVOY_CONFIG: configPaths.pi,
        // The run's heartbeat, which the stack's own sessions beat at.
        ENVOY_HEARTBEAT_MS: String(heartbeatMs),
      },
      stdin: "pipe",
      stdout: Bun.file(output),
      stderr: Bun.file(join(evidence, `${name}-stderr.log`)),
    });
    const controller = recordProcess(fixture.pid);
    emit({ kind: "process-owned", role: "codex-fixture", fixture: name, ...controller });
    let closed = false;
    const close = async () => {
      if (!closed) {
        closed = true;
        await fixture.stdin.end();
      }
      requireCondition(
        (await fixture.exited) === 0,
        `served ${name} Codex fixture failed; evidence ${evidence}`
      );
    };
    fixtureClosers.add(close);
    const records = (): ({ kind: string } & Record<string, unknown>)[] =>
      completeLines(readFileSync(output, "utf8")).map((line) => JSON.parse(line));
    const record = await waitFor(`the installed ${name} Codex fixture`, () => {
      requireCondition(
        alive(controller),
        `served ${name} Codex setup exited; evidence ${evidence}`
      );
      return records().find((row) => row.kind === ready);
    });
    return {
      ready: record as unknown as Ready,
      controller,
      records,
      input: (line: string) => {
        fixture.stdin.write(`${line}\n`);
        fixture.stdin.flush();
      },
      close: async () => {
        await close();
        fixtureClosers.delete(close);
      },
    };
  };
  if (runsCodexAdmission) {
    for (const capability of ["missing", "disabled", "untrusted"] as const) {
      const fixture = await servedFixture<ServedCodex>(
        `codex-${capability}`,
        "packages/claude-envoy/tests/codex-native-admission.ts",
        ["--served", capability],
        "served-codex-ready"
      );
      if (fixture.ready.capability !== capability)
        throw new Error("the served Codex fixture has no matching ready record");
      emit({ ...fixture.ready, kind: "codex-ready", controller: fixture.controller });
      await codexAdmission(surface, fixture.ready, wire, configs.pi.envoy.url);
      await fixture.close();
    }
  }
  if (codexRecoveryCases.length > 0) {
    const recoveryProcess = join(root, "packages/claude-envoy/tests/codex-served-recovery.ts");
    await codexRecovery(
      {
        ...surface,
        listener: configs.pi.envoy.url,
        heartbeatMs,
        arm,
        holdAnswer,
        stopGroup,
        start: (directory, name, argv) => {
          mkdirSync(directory, { recursive: true });
          const output = join(directory, `${name}.jsonl`);
          const stderr = join(directory, `${name}-stderr.log`);
          const child = Bun.spawn(["setsid", process.execPath, recoveryProcess, ...argv], {
            cwd: directory,
            // The served stack's configuration alone: no variable of the caller names another
            // Dispatch, listener or credential to the session process.
            env: {
              PATH: process.env.PATH ?? "",
              HOME: directory,
              TMPDIR: directory,
              ENVOY_CONFIG_FILE: configPaths.pi,
            },
            stdin: "pipe",
            stdout: Bun.file(output),
            stderr: Bun.file(stderr),
          });
          let inputOpen = true;
          const endInput = async () => {
            if (!inputOpen) return;
            inputOpen = false;
            await child.stdin.end();
          };
          // A resumed process reads nothing; a taking process is handed its frame, and cleanup
          // closes the stdin of one that never was.
          if (argv[0] === "take") fixtureClosers.add(endInput);
          else void endInput();
          const owned = recordProcess(child.pid);
          ownedProcesses.set(owned.pid, owned);
          emit({ kind: "process-owned", role: `codex-recovery-${name}`, directory, ...owned });
          return {
            owned,
            output,
            stderr,
            input: (line) => {
              child.stdin.write(`${line}\n`);
              void endInput();
            },
          };
        },
        storedFrame: async (subject, id) => {
          try {
            const stored = await manager.streams.getMessage("ENVOY_NOTIFICATIONS", {
              last_by_subj: subject,
            });
            const raw: string = stored.string();
            return raw.includes(id) ? { subject: stored.subject, raw } : undefined;
          } catch (error) {
            // JetStream's "no message found" (10037): the listener has stored nothing there yet.
            if (jetStreamErrorCode(error) === 10037) return undefined;
            throw error;
          }
        },
      },
      wire,
      codexRecoveryCases
    );
  }
  for (const sharedCase of sharedCodexCases) {
    const fixture = await servedFixture<ServedSharedCodex>(
      `codex-shared-${sharedCase}`,
      "packages/claude-envoy/tests/codex-shared-admission.ts",
      sharedCodexFixture[sharedCase],
      "served-codex-shared-ready"
    );
    emit({ ...fixture.ready, kind: "codex-shared-ready", controller: fixture.controller });
    requireCondition(
      fixture.ready.version === "codex-cli 0.173.0",
      "the served shared Codex version changed"
    );
    let sequence = 0;
    // Gives the fixture one command and resolves with its answer: its record of that sequence.
    const command = async (op: Record<string, unknown>) => {
      const order = ++sequence;
      fixture.input(JSON.stringify({ ...op, sequence: order }));
      return waitFor(`the shared fixture's answer to ${op.op} ${order}`, () => {
        requireCondition(
          alive(fixture.controller),
          `served ${sharedCase} shared Codex fixture exited; evidence ${evidence}`
        );
        return fixture.records().find((row) => row.sequence === order);
      });
    };
    const host: SharedCodexHost = {
      queue: async (text, id) => {
        const answer = await command({
          op: "queue",
          text,
          ...(id === undefined ? {} : { dispatchMessageId: id }),
        });
        requireCondition(
          answer.kind === "served-codex-queued",
          `codex queue failed: ${answer.error}`
        );
      },
      end: async () => (await command({ op: "end" })) as unknown as SharedCodexEnded,
      resume: async (admission) =>
        (await command({ op: "resume", admission })) as unknown as SharedCodexResumed,
    };
    if (sharedCase === "trusted" || sharedCase === "control-a")
      await codexSharedDelivered(surface, fixture.ready, wire, configs.pi.envoy.url, host);
    else if (sharedCase === "untrusted" || sharedCase === "control-b")
      await codexSharedRefused(surface, fixture.ready, wire, configs.pi.envoy.url);
    else
      await codexSharedRecovery(
        sharedCase,
        {
          ...surface,
          listener: configs.pi.envoy.url,
          heartbeatMs,
          boundMs,
          arm,
          holdAnswer,
        },
        fixture.ready,
        host,
        wire
      );
    await fixture.close();
  }
  await nats.close();
  closeBus = undefined;
  await context.close();
  context = undefined;
  emit(
    selection === "all"
      ? { kind: "all-scenarios-passed", evidence }
      : { kind: "selected-scenario-passed", scenario: selection, evidence }
  );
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
  for (const held of answerHolds) held.release.resolve("answer");
  for (const hold of modelHolds.values()) hold.resolve();
  // A failed close must not skip the stack's service/database teardown or hide the proof error.
  await cleanup(() => context?.close());
  for (const close of fixtureClosers) await cleanup(close);
  for (const owned of ownedProcesses.values()) await cleanup(() => stopGroup(owned, "SIGKILL"));
  for (const descriptor of inputs) await cleanup(() => closeSync(descriptor));
  for (const [path, original] of originals)
    await cleanup(() => writeFileSync(path, original, { mode: 0o600 }));
  await cleanup(() => closeBus?.());
  await cleanup(() => stopHarness?.());
  await cleanup(() => stopProxy?.());
  await cleanup(() => stopModel?.());
  await cleanup(() => emit({ kind: "evidence", path: evidence }));
  await cleanup(() => closeSync(events));
}
if (failures.length === 1) throw failures[0];
if (failures.length > 1)
  throw new AggregateError(failures, "Native Send proof or cleanup failed", { cause: failures[0] });
