import { Database } from "bun:sqlite";
import {
  appendFileSync,
  existsSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { isDeepStrictEqual } from "node:util";
import { connect, StringCodec } from "nats";
import { createCodexDelivery } from "../../../packages/claude-envoy/src/codex/codex-delivery";
import { acceptingCodexOwner } from "../../../packages/claude-envoy/src/codex/codex-owner";
import { codexStandbyLogFile } from "../../../packages/claude-envoy/src/codex/codex-standby";
import { readTakenMessages } from "../../../packages/claude-envoy/src/taken-messages";
import { legacyAgentSubject } from "../../../packages/contracts/src/subject";
import {
  codexLaunchForPid,
  codexThreadAdmission,
} from "../../../packages/envoy-client/src/codex-dispatch";
import { hasErrnoCode } from "../../../packages/envoy-client/src/errors";
import { RelayHeader } from "../../../packages/envoy-client/src/relay-frame";
import { createEnvoyClient } from "../../../packages/envoy-client/src/transport";
import { blocks, type Fields, fields, Journal, text } from "./live-conversation-runtime";
import { liveSocketURL, SCRIPT_WEB_BUILD } from "./live-socket";
import {
  channelSource,
  checkConfig,
  relaySource,
  secondQueueClient,
} from "./no-native-ask-codex-control";
import {
  assertOffer,
  asyncMessage,
  liteModel,
  nativeTools,
  planQuestion,
  refusal,
  result,
  shellAskArgs,
  shellLine,
  type Turn,
} from "./no-native-ask-codex-model";
import {
  type CodexOptions,
  codexRuntime,
  type LaunchRecord,
  type WireRow,
  waitFor,
} from "./no-native-ask-codex-runtime";
import { changePolicyAtSideStart } from "./no-native-ask-codex-side";
import { type Case, inbox, type Rig, requireCase } from "./no-native-ask-common";

type Runtime = Awaited<ReturnType<typeof codexRuntime>>;
type Pane = Awaited<ReturnType<Runtime["pane"]>>;

export function findQueuedTake(
  rows: readonly WireRow[],
  queued: WireRow,
  thread: string,
  afterSequence: number
) {
  const { input, clientUserMessageId: queueId } = fields(queued.forwarded.params);
  if (typeof queueId !== "string" || !queueId || !Array.isArray(input)) return undefined;
  if (
    rows.some((row) => {
      const request = fields(row.forwarded.params);
      return (
        row.direction === "client" &&
        row.sequence > afterSequence &&
        row.sequence !== queued.sequence &&
        Array.isArray(request.input) &&
        request.clientUserMessageId === queueId
      );
    })
  )
    return undefined;
  return rows.find((row) => {
    const params = fields(row.packet.params);
    const item = fields(params.item);
    return (
      row.direction === "server" &&
      row.connection === queued.connection &&
      row.sequence > queued.sequence &&
      row.packet.method === "item/completed" &&
      params.threadId === thread &&
      item.type === "userMessage" &&
      item.clientId === queueId &&
      isDeepStrictEqual(item.content, input)
    );
  });
}

export function liveQuestionSurface(row: Fields, marker: string): boolean {
  const data = fields(row.data);
  const frames = row.event === "frame" ? [data] : row.event === "replay" ? blocks(data.frames) : [];
  return frames.some((frame) => {
    if (frame.kind === "question") return JSON.stringify(frame).includes(marker);
    if (frame.kind !== "message") return false;
    const message = fields(frame.message);
    return blocks(message.parts).some((part) =>
      part.kind === "question" || part.type === "question"
        ? JSON.stringify(part).includes(marker)
        : message.role === "assistant" && part.type === "text" && text(part.text).includes(marker)
    );
  });
}

export function observeLive(rig: Rig, thread: string, directory: string) {
  const BunWebSocket = WebSocket as unknown as new (
    url: string,
    options: { headers: Record<string, string> }
  ) => WebSocket;
  const socket = new BunWebSocket(liveSocketURL(rig.stack.url, SCRIPT_WEB_BUILD).href, {
    headers: { "X-Dispatch-User": rig.stack.person },
  });
  const frames: Fields[] = [];
  const sub = crypto.randomUUID();
  socket.onopen = () =>
    socket.send(
      JSON.stringify({ type: "subscribe", sub, view: { kind: "agent", session_id: thread } })
    );
  socket.onmessage = ({ data }) => {
    const row = fields(JSON.parse(String(data)));
    if (row.sub !== sub) return;
    frames.push(row);
    appendFileSync(join(directory, `${thread}.live.jsonl`), `${JSON.stringify(row)}\n`);
  };
  return {
    see: (marker: string) =>
      waitFor(
        `the live view's stream to show ${marker}`,
        async () =>
          frames.find(
            (row) =>
              (row.event === "frame" || row.event === "replay") &&
              JSON.stringify(row.data).includes(marker)
          ),
        50_000
      ),
    noQuestion(marker: string) {
      requireCase(
        frames.some(({ event }) => event === "frame" || event === "replay"),
        "No live view data was captured"
      );
      requireCase(
        !frames.some((row) => liveQuestionSurface(row, marker)),
        `The live view exposed a question or agent message carrying ${marker}`
      );
    },
    close: () => socket.close(),
  };
}

type Live = ReturnType<typeof observeLive>;

type Send = { id: string; body: string; author: Fields };
async function send(
  rig: Rig,
  thread: string,
  body: string,
  delivery = "steer",
  options: { connectedOnly?: boolean } = {}
): Promise<Send> {
  const response = await fetch(`${rig.stack.url}/api/v1/agents/${thread}/messages`, {
    method: "POST",
    headers: { "X-Dispatch-User": rig.stack.person, "Content-Type": "application/json" },
    body: JSON.stringify({
      body,
      delivery,
      ...(options.connectedOnly ? { connected_only: true } : {}),
    }),
    signal: AbortSignal.timeout(20_000),
  });
  const reply = fields(await response.json());
  const id = text(reply.id);
  const author = fields(reply.author);
  requireCase(
    response.ok && id && reply.body === body && author.kind === "user",
    `Dispatch did not store the person's Send: ${JSON.stringify(reply)}`
  );
  return { id, body, author };
}

async function attempt(rig: Rig, message: Send, thread: string) {
  const reply = await fetch(`${rig.stack.url}/api/v1/messages/${message.id}`, {
    headers: { "X-Dispatch-User": rig.stack.person },
    signal: AbortSignal.timeout(15_000),
  });
  requireCase(reply.ok, `Dispatch cannot read Send ${message.id}: HTTP ${reply.status}`);
  const details = fields(fields(await reply.json()).message);
  return blocks(details.deliveries).find((row) => row.session_id === thread) ?? {};
}

async function codexReceiver(rig: Rig, thread: string) {
  const reply = await fetch(`${rig.stack.listener}/v1/sessions?ids=${encodeURIComponent(thread)}`, {
    signal: AbortSignal.timeout(5_000),
  });
  requireCase(reply.ok, `Envoy sessions read failed: HTTP ${reply.status}`);
  const rows: unknown = await reply.json();
  requireCase(Array.isArray(rows), "Envoy sessions did not return its registration list");
  return blocks(rows).find(
    (row) => row.session_id === thread && row.plugin === "@sjawhar/codex-envoy"
  );
}

function waitUntilRegistered(rig: Rig, thread: string) {
  return waitFor("the Codex receiver registration", () => codexReceiver(rig, thread), 40_000);
}

export async function sendAndTake(
  rig: Rig,
  runtime: Runtime,
  thread: string,
  pane: Pane,
  stream?: Live,
  secondClient = false
) {
  await waitUntilRegistered(rig, thread);
  const body = `Codex Send ${crypto.randomUUID()}`;
  const delivery = await send(rig, thread, body);
  const queued = await waitFor(
    "the relay's queue add",
    async () =>
      runtime.wire.backend.find(
        ({ direction, packet }) =>
          direction === "client" &&
          packet.method === "thread/queue/add" &&
          fields(packet.params).threadId === thread &&
          JSON.stringify(packet.params).includes(body)
      ),
    30_000
  );
  const queueId = text(fields(queued.packet.params).clientUserMessageId);
  requireCase(
    /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/iu.test(queueId),
    "The queue identity was not a version-7 UUID"
  );
  const actual = await waitFor(
    "the Dispatch take marker and Send receipt",
    async () => {
      const row = await attempt(rig, delivery, thread);
      return row.accepted_as === "user_turn" &&
        row.accepted_at &&
        (await hasTaken(runtime, thread, delivery.id))
        ? row
        : undefined;
    },
    50_000
  );
  requireCase(
    fields(actual.requested_by).id === delivery.author.id,
    "Dispatch recorded the take with a different sender"
  );
  await waitFor(
    "the marked Send in the terminal and rollout",
    async () =>
      (pane.screen().includes(body) && runtime.rollout(thread).includes(body)) || undefined,
    30_000
  );
  const frame = stream ? await stream.see(body) : undefined;
  if (frame)
    requireCase(JSON.stringify(frame).includes(delivery.id), "Live view lost the stored Send ID");
  const clients = new Set(runtime.wire.backend.map(({ connection }) => connection));
  const terminalClient = runtime.wire.backend.find(
    ({ direction, packet }) => direction === "client" && packet.method === "thread/start"
  )?.connection;
  requireCase(
    terminalClient !== undefined &&
      clients.size === (secondClient ? 2 : 1) &&
      (queued.connection !== terminalClient) === secondClient,
    "The queue request used the wrong app-server client"
  );
  const witness = { ...delivery, thread, queueId, sender: delivery.author, actual, frame };
  writeFileSync(join(runtime.evidence, `${delivery.id}.take.json`), JSON.stringify(witness));
  return witness;
}

export async function standaloneCase<T>(
  runtime: Runtime,
  exercise: (call: (method: string, params: Fields) => Promise<Fields>) => Promise<T>,
  marker?: string
) {
  const child = Bun.spawn([runtime.codex, "app-server", "--stdio"], {
    cwd: runtime.cwd,
    env: { ...runtime.env, ...(marker ? { DISPATCH_CODEX_PROCESS: marker } : {}) },
    stdin: "pipe",
    stdout: "pipe",
    stderr: Bun.file(join(runtime.evidence, "standalone.stderr")),
  });
  const path = join(runtime.evidence, `standalone-${child.pid}.jsonl`);
  const journal = new Journal(path);
  let id = 0;
  const reader = (async () => {
    const decoder = new TextDecoder();
    for await (const chunk of child.stdout)
      appendFileSync(path, decoder.decode(chunk, { stream: true }));
    appendFileSync(path, decoder.decode());
  })();
  async function call(method: string, params: Fields) {
    const sequence = ++id;
    child.stdin.write(`${JSON.stringify({ id: sequence, method, params })}\n`);
    await child.stdin.flush();
    const reply = await waitFor(
      `${method} on standalone stdio`,
      async () => (await journal.read()).find((row) => row.id === sequence),
      25_000
    );
    requireCase(reply.error === undefined, `${method} failed: ${JSON.stringify(reply.error)}`);
    return fields(reply.result);
  }
  try {
    await call("initialize", {
      clientInfo: { name: "no-native-ask", version: "1" },
      capabilities: { experimentalApi: true },
    });
    child.stdin.write('{"method":"initialized","params":{}}\n');
    await child.stdin.flush();
    return await exercise(call);
  } finally {
    child.kill();
    await child.exited;
    await reader;
  }
}

export function queueRows(home: string, thread: string) {
  const file = join(home, "queue_1.sqlite");
  if (!existsSync(file)) return [];
  const db = new Database(file, { readonly: true });
  try {
    return db
      .query<{ id: string; payload_json: string }, [string]>(
        "SELECT id, payload_json FROM queued_items WHERE thread_id = ? ORDER BY queue_order"
      )
      .all(thread);
  } finally {
    db.close();
  }
}

function launchDirectory(launch: LaunchRecord) {
  const row = readFileSync(`/proc/${launch.pid}/environ`, "utf8");
  requireCase(
    row.split("\0").includes(`DISPATCH_CODEX_PROCESS=${launch.marker}`),
    "Launch record does not match the app server's marker"
  );
  return launch.directory;
}

async function plainTurn(rig: Rig, runtime: Runtime, tui: Pane, turn: Turn) {
  await runtime.play(tui, turn, true, true);
  requireCase(
    turn.requests.some(
      ({ leaf }) =>
        leaf.includes(planQuestion) &&
        leaf.some((name) => name === "exec" || name === "exec_command")
    ),
    "Plain Plan did not offer its question and ordinary shell tools"
  );
  requireCase(
    result(turn, "native"),
    "Answering the native question returned nothing to the model"
  );
  for (const tool of ["dispatch", "envoy_list", "shell"])
    requireCase(
      result(turn, tool).includes(refusal),
      `Plain Codex ${tool} did not return the launcher refusal`
    );
  return inbox(rig, turn.ask, false);
}

function hasTaken(runtime: Runtime, thread: string, message: string) {
  return readTakenMessages(runtime.pluginData, thread, new Set([message])).then((ids) =>
    ids.has(message)
  );
}

async function retainedTurn(runtime: Runtime, tui: Pane, name: string) {
  const turn = runtime.model.turn(name, "", { shell: true });
  await runtime.play(tui, turn, false);
  assertOffer(turn, []);
  const thread = runtime.turnThread(turn.prompt);
  requireCase(runtime.mark(thread) === "admitted", `The seeded thread ${thread} was refused`);
  await waitFor(
    "the seeded turn in its own rollout",
    async () => runtime.rollout(thread).includes(turn.prompt) || undefined,
    10_000
  );
  return thread;
}

export function assertSharedSqliteRequirement(runtime: Runtime, launch: LaunchRecord) {
  const path = runtime.home;
  requireCase(
    runtime.wire.backend.some(({ direction, packet }) => {
      const requirement = text(fields(fields(packet.result).requirements).sqliteHome);
      if (direction !== "server" || !requirement) return false;
      return (
        resolve(requirement.startsWith("file:") ? fileURLToPath(requirement) : requirement) ===
        resolve(path)
      );
    }),
    `The native requirements response did not name ${path} as sqliteHome`
  );
  assertOpenQueue(launch, path);
}

function assertOpenQueue(launch: LaunchRecord, sqlite: string) {
  requireCase(
    readdirSync(`/proc/${launch.pid}/fd`).some((fd) => {
      try {
        return readlinkSync(`/proc/${launch.pid}/fd/${fd}`) === join(sqlite, "queue_1.sqlite");
      } catch {
        return false;
      }
    }),
    `The native app server ${launch.pid} did not open ${join(sqlite, "queue_1.sqlite")}`
  );
}

export type ResumeDispositionBlock = { name: string; issue: string; url: string; reason: string };

export function deferredResumeDisposition(mode: string): ResumeDispositionBlock | undefined {
  if (mode !== "plain-resume-after-release" && mode !== "plain-resume-after-sigkill")
    return undefined;
  return {
    name: `codex-${mode}`,
    issue: "TEST-10057",
    url: "https://dispatch.example.invalid/issues/TEST-10057",
    reason:
      "Dispatch can record a Send as sent without a native take. Once fixed, this assertion will require Dispatch's state to be undelivered for each Send no thread took.",
  };
}

type ResumeReceipt = { role: "private queue" | "staged" | "fresh"; send: string; attempt: Fields };

export function assertPlainResumeReceipts(
  receipts: readonly ResumeReceipt[],
  disposition: "control" | "blocked" | "required"
) {
  for (const { role, send, attempt } of receipts) {
    const state = text(attempt.state);
    requireCase(state, `Dispatch returned no delivery state for ${role} Send ${send}`);
    if (disposition === "control" || state === "queued" || state === "failed") continue;
    requireCase(
      disposition === "blocked" &&
        role !== "fresh" &&
        state === "sent" &&
        attempt.accepted_as === "user_turn",
      `Dispatch did not record ${role} Send ${send} as undelivered after plain resume: state=${state} accepted_as=${text(attempt.accepted_as)}`
    );
  }
}

export function deliveryCases(rig: Rig): Case[] {
  const cases: Case[] = [];
  const add = (
    name: string,
    execute: (runtime: Runtime) => Promise<string>,
    options: CodexOptions = {}
  ) => {
    cases.push({
      name: `codex-${name}`,
      async run() {
        const runtime = await codexRuntime(rig, name, options);
        try {
          return await execute(runtime);
        } finally {
          await runtime.close();
        }
      },
    });
  };
  add("standalone-command-exec", async (runtime) => {
    const tui = await runtime.pane("served", [runtime.dispatch, "codex"]);
    await retainedTurn(runtime, tui, "launch marker");
    const launch = runtime.record();
    launchDirectory(launch);
    for (const marker of [undefined, launch.marker]) {
      const question = `Standalone question ${crypto.randomUUID()}`;
      await standaloneCase(
        runtime,
        async (call) => {
          const answer = await call("command/exec", {
            command: [
              "/bin/bash",
              "-c",
              `[ -z "\${CODEX_THREAD_ID+x}" ] && printf "thread-unset\\n"; ${shellLine(["dispatch", ...shellAskArgs(rig, question)])}`,
            ],
            cwd: runtime.cwd,
            sandboxPolicy: { type: "dangerFullAccess" },
          });
          requireCase(
            answer.exitCode !== 0 &&
              text(answer.stdout).includes("thread-unset") &&
              `${text(answer.stdout)}${text(answer.stderr)}`.includes(refusal),
            "Standalone command/exec was recognized or supplied a thread ID"
          );
          await inbox(rig, question, false);
        },
        marker
      );
    }
    return "standalone refused with and without a copy of the launch marker";
  });
  for (const name of ["plain-shared", "nested-shared", "nested-no-daemon"] as const) {
    add(name, async (runtime) => {
      const nested = name.startsWith("nested")
        ? await runtime.pane("served", [runtime.dispatch, "codex"])
        : undefined;
      if (nested) await retainedTurn(runtime, nested, "outer managed thread");
      if (name !== "nested-no-daemon") runtime.shared();
      const turn = runtime.model.turn(name, planQuestion, {
        dispatch: true,
        shell: true,
        envoy: true,
      });
      const tui = await runtime.pane(
        "plain",
        [runtime.codex, ...(name === "nested-no-daemon" ? ["--no-daemon"] : [])],
        { nested }
      );
      const receipt = await plainTurn(rig, runtime, tui, turn);
      requireCase(
        !existsSync(join(runtime.evidence, "mcp-dispatch.jsonl")),
        "The plain Codex MCP call launched a Dispatch subprocess"
      );
      requireCase(
        existsSync(join(runtime.evidence, "hook-runs.jsonl")),
        "The plain Codex fixture did not run a trusted hook"
      );
      const id = /PROOF_CALLER thread=([0-9a-f-]{36})/u.exec(result(turn, "shell"))?.[1];
      requireCase(id, "Could not resolve the plain thread from its shell process");
      const marker = `Plain Codex foreign Send ${crypto.randomUUID()}`;
      const denied = await send(rig, id, marker);
      const row = await waitFor(
        "Dispatch's delivery record for the plain thread",
        async () => {
          const stored = await attempt(rig, denied, id);
          return stored.state && stored.state !== "pending" ? stored : undefined;
        },
        30_000
      );
      requireCase(
        !row.accepted_at &&
          row.state !== "sent" &&
          !runtime.rollout(id).includes(marker) &&
          !tui.screen().includes(marker),
        "Dispatch delivered a message to plain Codex"
      );
      if (nested && name === "nested-no-daemon")
        requireCase(
          result(turn, "shell").includes(runtime.record().marker),
          "Nested embedded Codex did not inherit the genuine marker"
        );
      return receipt;
    });
  }

  for (const control of [false, true])
    add(
      control ? "control-recognition-delivery" : "plain-receiver-delivery-refusal",
      async (runtime) => {
        runtime.shared();
        const tui = await runtime.pane("plain", [runtime.codex]);
        const seed = runtime.model.turn("plain receiver identity", "", { shell: true });
        await runtime.play(tui, seed, false);
        const witness = result(seed, "shell");
        const thread = /PROOF_CALLER thread=([0-9a-f-]{36})/u.exec(witness)?.[1];
        const pid = Number(/PROOF_CODEX_PID (\d+)/u.exec(witness)?.[1]);
        requireCase(
          thread &&
            Number.isSafeInteger(pid) &&
            pid > 1 &&
            runtime.rollout(thread).includes(seed.prompt),
          "The plain receiver's real process and thread were not observed"
        );
        requireCase(
          codexThreadAdmission(codexLaunchForPid(pid, runtime.env), thread) === "refused",
          "The plain receiver resolved to an admitted launch"
        );
        const nats = await connect({
          servers: rig.stack.nats,
          maxReconnectAttempts: 0,
          timeout: 10_000,
        });
        const client = createEnvoyClient({ baseUrl: rig.stack.listener, fetch });
        const epoch = crypto.randomUUID();
        const marker = `Seeded receiver Send ${crypto.randomUUID()}`;
        let decision: { taken: boolean; detail: string } | undefined;
        const codec = StringCodec();
        const receiver = createCodexDelivery({
          sessionId: () => thread,
          inboxDirectory: (id) => join(runtime.pluginData, "codex-inbox", id),
          admission: () =>
            control
              ? "admitted"
              : codexThreadAdmission(codexLaunchForPid(pid, runtime.env), thread),
          async queue(item) {
            const receipt = runtime.run([
              runtime.codex,
              "queue",
              "--thread",
              thread,
              `--message=${item.content}`,
            ]).stdout;
            requireCase(
              receipt.includes(`for thread ${thread}.`),
              `Native queue did not accept the Send: ${receipt}`
            );
            await waitFor(
              "the native queue makes the Send visible to plain Codex",
              async () =>
                (runtime.rollout(thread).includes(marker) && tui.screen().includes(marker)) ||
                undefined,
              30_000
            );
          },
          warn: (message) =>
            appendFileSync(join(runtime.evidence, "receiver-warnings.log"), `${message}\n`),
        });
        try {
          const { delivery } = await client.subscribe({
            capabilities: ["steer"],
            delivery: { consumer: true, epoch },
            driving: true,
            directory: runtime.cwd,
            plugin: { name: "@sjawhar/codex-envoy", version: "0.0.0" },
            port: 0,
            selfSubscribed: true,
            sessionID: thread,
            title: "Seeded Codex receiver",
            topics: [legacyAgentSubject(thread)],
          });
          nats.subscribe(delivery.subject, {
            callback(error, message) {
              if (error) {
                decision = { taken: false, detail: error.message };
                return;
              }
              if (
                message.headers?.get(RelayHeader.probe) === "1" ||
                !codec.decode(message.data).includes(marker)
              ) {
                message.respond(codec.encode("done"));
                return;
              }
              appendFileSync(
                join(runtime.evidence, "delivery-gate.jsonl"),
                `${JSON.stringify({ thread, pid, marker, epoch })}\n`
              );
              message.respond(codec.encode("received"));
              void receiver.deliver({ content: marker }).then(
                () => {
                  message.respond(codec.encode("done"));
                  decision = { taken: true, detail: "" };
                },
                (failure: unknown) => {
                  message.respond(codec.encode("nak"));
                  decision = {
                    taken: false,
                    detail: failure instanceof Error ? failure.message : String(failure),
                  };
                }
              );
            },
          });
          await nats.flush();
          await waitUntilRegistered(rig, thread);
          const message = await send(rig, thread, marker);
          const outcome = await waitFor(
            "the seeded delivery gate's decision",
            async () => decision,
            40_000
          );
          requireCase(
            outcome.taken === control && (control || outcome.detail === refusal),
            "The seeded plain receiver made the wrong recognition decision"
          );
          const recorded = await attempt(rig, message, thread);
          requireCase(
            control ||
              (recorded.state &&
                !recorded.accepted_at &&
                !runtime.rollout(thread).includes(marker)),
            "Dispatch delivered a refused plain receiver Send"
          );
          writeFileSync(
            join(runtime.evidence, "delivery-receipt.json"),
            JSON.stringify({ recorded, outcome })
          );
          return `thread=${thread} send=${message.id} gate=${control ? "taken" : "refused"}`;
        } finally {
          await receiver.stop();
          await nats.close();
          await client.unregisterSession({ sessionID: thread });
        }
      }
    );
  const hostSession = "packages/envoy-client/src/dispatch-commands/host-session.ts";
  for (const gate of ["mcp", "cli"] as const) {
    add(
      `control-recognition-${gate}`,
      async (runtime) => {
        runtime.shared();
        const tui = await runtime.pane("plain", [runtime.codex]);
        const turn = runtime.model.turn(`plain recognition ${gate}`, planQuestion, {
          dispatch: true,
          shell: true,
        });
        await runtime.play(tui, turn, true, true);
        if (gate === "mcp") {
          const path = join(runtime.evidence, "mcp-dispatch.jsonl");
          requireCase(
            result(turn, "dispatch") &&
              existsSync(path) &&
              readFileSync(path, "utf8").trim().length > 0,
            "The unguarded Dispatch tool did not launch its subprocess"
          );
        } else {
          requireCase(!result(turn, "shell").includes(refusal), "The shell guard was still active");
        }
        return inbox(rig, turn.ask, gate === "cli");
      },
      {
        control:
          gate === "mcp"
            ? {
                target: "channel",
                changes: [
                  {
                    source: channelSource,
                    find: "!codexThreadAdmitted(nearestCodexLaunch(process.env)?.launch, thread)",
                    replace: "false",
                  },
                ],
              }
            : {
                target: "launcher",
                changes: [
                  {
                    source: hostSession,
                    find: "return codexThreadAdmitted(nearest?.launch, env.CODEX_THREAD_ID) ? undefined : CODEX_REFUSAL;",
                    replace: "return undefined;",
                  },
                ],
              },
      }
    );
  }

  for (const control of [false, true])
    add(
      control ? "control-recognition-session-start" : "plain-session-start-open-ask",
      async (runtime) => {
        const served = await runtime.pane("served", [runtime.dispatch, "codex"]);
        await runtime.thread("thread/start");
        await runtime.trust();
        const start = runtime.wire.terminal.length;
        await served.send("/new");
        const id = await runtime.thread("thread/start", start);
        const authored = runtime.model.turn("seed an open ask", "", { shell: true });
        await runtime.play(served, authored);
        const receipt = await inbox(rig, authored.ask, true);
        requireCase(
          runtime.turnThread(authored.prompt) === id,
          "The open ask was seeded on a different thread"
        );
        await served.send("/exit");
        await waitFor(
          "release of the seeded thread's writer lock",
          async () => {
            served.requireCommandAccepted();
            return (
              runtime.run(
                [
                  "flock",
                  "--nonblock",
                  join(runtime.home, "thread-writer-locks", `${id}.lock`),
                  "/bin/true",
                ],
                {},
                true
              ).status === 0 || undefined
            );
          },
          25_000
        );
        const log = join(runtime.evidence, "hook-runs.jsonl");
        const before = readFileSync(log, "utf8").length;
        const plain = await runtime.pane("plain", [runtime.codex, "--no-daemon", "resume", id]);
        const turn = runtime.model.turn("plain resume with an open ask", planQuestion, {
          dispatch: true,
          shell: true,
          envoy: true,
        });
        await plainTurn(rig, runtime, plain, turn);
        requireCase(
          readFileSync(log, "utf8").slice(before).includes("session-start"),
          "The plain resume did not execute the trusted session-start hook"
        );
        const context = turn.requests.some(({ input }) =>
          input.some(
            (item) => item.role === "developer" && JSON.stringify(item).includes(authored.ask)
          )
        );
        requireCase(
          context === control,
          "The open ask appeared on the wrong side of the SessionStart gate"
        );
        return `thread=${id} open-ask=${receipt} recovered=${context}`;
      },
      control
        ? {
            control: {
              target: "session-hook",
              changes: [
                {
                  source: "packages/claude-envoy/hooks/codex-hook.ts",
                  find: "if (launch === undefined ? !codexWorkerLaunch(process.env) : !codexThreadAdmitted(launch, input.session_id)) {",
                  replace: "if (false) {",
                },
                {
                  source: "packages/claude-envoy/hooks/codex-hook.ts",
                  find: "if (launchMarker === undefined && !(await codexWorkerAdmitted(process.env, input.session_id))) return",
                  replace: "",
                },
              ],
            },
          }
        : {}
    );

  add("exec-matches-dispatch-off", async (runtime) => {
    const baseline = await codexRuntime(rig, "exec-off", { dispatch: false });
    try {
      const read = async (current: Runtime, label: string) => {
        const turn = current.model.turn(label, planQuestion, {
          dispatch: true,
          envoy: true,
          shell: true,
        });
        const child = Bun.spawn(
          [
            current.codex,
            "exec",
            "--skip-git-repo-check",
            "--dangerously-bypass-hook-trust",
            turn.prompt,
          ],
          {
            cwd: current.cwd,
            env: current.env,
            stdout: "pipe",
            stderr: "pipe",
            signal: AbortSignal.timeout(70_000),
          }
        );
        const [stdout, stderr, status] = await Promise.all([
          new Response(child.stdout).text(),
          new Response(child.stderr).text(),
          child.exited,
        ]);
        const path = join(current.evidence, "exec.log");
        const output = stdout + stderr;
        writeFileSync(path, output);
        current.inspectHookConsole("execLogs", path, output, turn.requests);
        requireCase(
          status === 0 && stdout.includes(turn.finish) && result(turn, "native"),
          `codex exec failed: ${stderr}`
        );
        await inbox(rig, turn.ask, false);
        return turn;
      };
      const off = await read(baseline, "Dispatch disabled in exec");
      const on = await read(runtime, "Dispatch configured in exec");
      requireCase(
        JSON.stringify(on.requests.map(({ leaf }) => leaf)) ===
          JSON.stringify(off.requests.map(({ leaf }) => leaf)) &&
          result(on, "native") === result(off, "native"),
        "Dispatch changed the native exec tools or result"
      );
      requireCase(
        ["dispatch", "envoy_list", "shell"].every((tool) => result(on, tool).includes(refusal)),
        "codex exec used Dispatch"
      );
      return `configured=${on.requests.length} disabled=${off.requests.length} Inbox receipts absent`;
    } finally {
      await baseline.close();
    }
  });
  add("plain-resume-writer-lock", async (runtime) => {
    const tui = await runtime.pane("served", [runtime.dispatch, "codex"]);
    const thread = await retainedTurn(runtime, tui, "hold writer lock");
    const lock = join(runtime.home, "thread-writer-locks", `${thread}.lock`);
    const probe = runtime.run(
      ["flock", "--shared", "--nonblock", "--conflict-exit-code", "42", lock, "/bin/true"],
      {},
      true
    );
    requireCase(probe.status === 42, "The served app server does not hold the writer lock");
    const plain = await runtime.pane("plain", [runtime.codex, "--no-daemon", "resume", thread], {
      expectExit: true,
    });
    await waitFor(
      "Codex's writer-lock refusal",
      async () => plain.screen().includes("This conversation is open in another app") || undefined,
      20_000
    );
    return `thread=${thread} plain resume refused by the writer lock`;
  });

  {
    let handoff:
      | {
          prompt: string;
          forwarded: ReturnType<typeof Promise.withResolvers<void>>;
          resumed: boolean;
          control: boolean;
        }
      | undefined;
    const removedHandoff = "proof/removed-queue-handoff";
    const matches = ({ route, direction, packet }: WireRow, prompt: string) =>
      route === "backend" &&
      direction === "client" &&
      packet.method === "thread/queue/add" &&
      blocks(fields(packet.params).input).some(
        ({ text: input }) => typeof input === "string" && input.includes(prompt)
      );
    add(
      "dispatch-resume-queued-send",
      async (runtime) => {
        async function readAsSender(path: string) {
          const answer = await fetch(`${rig.stack.url}${path}`, {
            headers: { "X-Dispatch-User": rig.stack.person },
            signal: AbortSignal.timeout(15_000),
          });
          requireCase(answer.ok, `Dispatch ${path} returned HTTP ${answer.status}`);
          return fields(await answer.json());
        }
        async function exercise(control: boolean) {
          const label = control ? "control" : "delivery";
          const cut = runtime.wire.terminal.length;
          const original = await runtime.pane(`served-${label}-start`, [runtime.dispatch, "codex"]);
          await runtime.thread("thread/start", cut);
          await runtime.trust();
          const next = runtime.wire.terminal.length;
          await original.send("/new");
          const thread = await runtime.thread("thread/start", next);
          requireCase(
            (await retainedTurn(runtime, original, `${label} before restart`)) === thread,
            "The original thread did not run"
          );
          await waitUntilRegistered(rig, thread);
          const old = runtime.record();
          const sqlite = join(launchDirectory(old), "sqlite");
          const replyBody = `Received after Dispatch-managed restart ${crypto.randomUUID()}`;
          let sent: Send | undefined;
          const turn = runtime.model.turn(`${label} queued Send across restart`, "", {
            reply: () => {
              requireCase(sent, "The old server ran the Send before it was recorded");
              return { message: sent.id, body: replyBody };
            },
          });
          const gate = {
            prompt: turn.prompt,
            forwarded: Promise.withResolvers<void>(),
            resumed: false,
            control,
          };
          handoff = gate;
          try {
            const sending = send(rig, thread, turn.prompt);
            void sending.catch(() => undefined);
            const held = await waitFor(
              "the original relay holding the real Send before its native queue write",
              async () => runtime.wire.backend.find((row) => matches(row, turn.prompt)),
              25_000
            );
            const conversation = await readAsSender(`/api/v2/agents/${thread}/messages?limit=200`);
            writeFileSync(
              join(runtime.evidence, `${label}-restart-conversation.json`),
              JSON.stringify(conversation)
            );
            const stored = blocks(conversation.items).find(
              (row) => row.body === turn.prompt && fields(row.author).kind === "user"
            );
            const id = text(stored?.id);
            requireCase(
              id,
              "The person's v2 conversation has no stored Send matching the held native queue request"
            );
            sent = { id, body: turn.prompt, author: fields(stored?.author) };
            const before = await attempt(rig, sent, thread);
            requireCase(
              before.session_id === thread &&
                !queueRows(sqlite, thread).some(({ payload_json }) =>
                  payload_json.includes(turn.prompt)
                ) &&
                !runtime.rollout(thread).includes(turn.prompt) &&
                !(await hasTaken(runtime, thread, sent.id)),
              `Send ${sent.id} had already reached Codex before restart`
            );
            writeFileSync(
              join(runtime.evidence, `${label}-restart-held.json`),
              JSON.stringify({ thread, sent, before, pid: old.pid, held })
            );
            process.kill(old.pid, "SIGKILL");
            await waitFor(
              "the original app server to exit and its launcher to remove the private queue",
              async () =>
                (!existsSync(`/proc/${old.pid}`) && !existsSync(old.directory)) || undefined,
              20_000
            );
            gate.forwarded.resolve();
            requireCase(
              (await sending).id === sent.id,
              "The Send POST and stored conversation identify different Sends"
            );
            const resumeCut = runtime.wire.terminal.length;
            gate.resumed = true;
            const live = observeLive(rig, thread, runtime.evidence);
            try {
              const resumed = await runtime.pane(`served-${label}-resume`, [
                runtime.dispatch,
                "codex",
                "resume",
                thread,
              ]);
              requireCase(
                (await runtime.thread("thread/resume", resumeCut)) === thread,
                "The Dispatch launcher resumed another thread"
              );
              const launch = runtime.record();
              requireCase(
                launch.pid !== old.pid &&
                  launch.marker !== old.marker &&
                  runtime.mark(thread, launch) === "admitted",
                "The resumed thread did not have a new admitted Dispatch host"
              );
              const queued = await waitFor(
                "the new Dispatch host handing over the original Send",
                async () =>
                  runtime.wire.backend.find(
                    (row) =>
                      row.sequence > held.sequence &&
                      row.connection !== held.connection &&
                      matches(row, turn.prompt)
                  ),
                40_000
              );
              const queueReply = await waitFor(
                "the resumed app server answering the queue handover",
                async () =>
                  runtime.wire.backend.find(
                    (row) =>
                      row.direction === "server" &&
                      row.connection === queued.connection &&
                      row.sequence > queued.sequence &&
                      row.packet.id === queued.packet.id &&
                      row.packet.method === undefined
                  ),
                10_000
              );
              if (control) {
                requireCase(
                  queued.forwarded.method === removedHandoff &&
                    queueReply.packet.error !== undefined,
                  "The removal control did not block the resumed native queue request"
                );
                const following = await retainedTurn(
                  runtime,
                  resumed,
                  "resumed host still runs an ordinary turn"
                );
                requireCase(
                  following === thread &&
                    !turn.requests.length &&
                    !runtime.rollout(thread).includes(turn.prompt) &&
                    !(await hasTaken(runtime, thread, sent.id)),
                  `Send ${sent.id} was taken with the native handover removed`
                );
                writeFileSync(
                  join(runtime.evidence, "restart-removal-control.json"),
                  JSON.stringify({ thread, sent, before, queued, queueReply, taken: false })
                );
                return `control-send=${sent.id} handover=rejected take=absent`;
              }
              requireCase(
                fields(fields(queueReply.packet.result).queuedSubmission).id &&
                  queueReply.packet.error === undefined,
                `The resumed app server did not accept the queued Send: ${JSON.stringify(queueReply.packet)}`
              );
              const queueId = text(fields(queued.packet.params).clientUserMessageId);
              requireCase(
                queueId && fields(queued.packet.params).threadId === thread,
                "The native queue request did not identify the resumed thread and input"
              );
              const nativeTake = await waitFor(
                "the resumed app server consuming the queued input",
                async () => findQueuedTake(runtime.wire.backend, queued, thread, held.sequence),
                35_000
              );
              const message = sent;
              const disposition = await waitFor(
                "the resumed thread's real take and the Send card's disposition",
                async () => {
                  const row = await attempt(rig, message, thread);
                  if (
                    row.state === "sent" &&
                    row.accepted_as === "user_turn" &&
                    row.accepted_at &&
                    (await hasTaken(runtime, thread, message.id))
                  )
                    return row;
                },
                35_000
              );
              requireCase(
                fields(disposition.requested_by).id === sent.author.id,
                "The Send card names a different sender"
              );
              const frame = await live.see(turn.prompt);
              requireCase(
                JSON.stringify(frame).includes(sent.id),
                "The live stream did not identify the original Send"
              );
              const receipt = await waitFor(
                "the matching reply in the person's Inbox and original Send card",
                async () => {
                  const card = await readAsSender(`/api/v1/messages/${message.id}`);
                  const reply = blocks(card.replies).find(
                    (row) =>
                      row.in_reply_to === message.id &&
                      row.body === replyBody &&
                      fields(row.author).id === thread
                  );
                  if (!reply?.id) return undefined;
                  const inboxRows = blocks(
                    (await readAsSender("/api/v2/me/inbox?type=thread")).items
                  );
                  const inboxRow = inboxRows
                    .map((row) => fields(row.thread))
                    .find(
                      (row) =>
                        row.kind === "agent" &&
                        row.thread_id === message.id &&
                        fields(row.reply).id === reply.id
                    );
                  if (inboxRow) return { card, reply, inboxRow };
                },
                25_000
              );
              await waitFor(
                "the native reply command result",
                async () => result(turn, "shell") || undefined,
                15_000
              );
              assertOffer(turn, []);
              requireCase(
                runtime.rollout(thread).includes(turn.prompt),
                "The original Send did not become a native turn and reply"
              );
              requireCase(
                findQueuedTake(runtime.wire.backend, queued, thread, held.sequence) === nativeTake,
                "Another Codex input request used the queue's client input ID"
              );
              writeFileSync(
                join(runtime.evidence, "restart-queued-send.json"),
                JSON.stringify({
                  thread,
                  sent,
                  original: old.pid,
                  resumed: launch.pid,
                  held,
                  queued,
                  queueReply,
                  nativeTake,
                  disposition,
                  frame,
                  ...receipt,
                })
              );
              return `thread=${thread} old-pid=${old.pid} resumed-pid=${launch.pid} send=${sent.id} take=recorded card=sent inbox-reply=${receipt.reply.id}`;
            } finally {
              live.close();
              const launch = runtime.record();
              process.kill(launch.pid, "SIGKILL");
              await waitFor(
                "the resumed launcher to stop",
                async () => !existsSync(launch.directory) || undefined,
                20_000
              );
            }
          } finally {
            handoff = undefined;
            gate.forwarded.resolve();
          }
        }
        const delivery = await exercise(false);
        return `${delivery} ${await exercise(true)}`;
      },
      {
        overlay: true,
        pause(row) {
          const gate = handoff;
          if (gate && !gate.resumed && matches(row, gate.prompt)) return gate.forwarded.promise;
        },
        modify(row) {
          const gate = handoff;
          if (gate?.resumed && gate.control && matches(row, gate.prompt))
            return { ...row.packet, method: removedHandoff };
          return row.packet;
        },
      }
    );
  }

  for (const mode of [
    "plain-resume-after-release",
    "plain-resume-after-sigkill",
    "control-post-tool-use-admission",
  ] as const) {
    const control = mode === "control-post-tool-use-admission";
    const killed = mode !== "plain-resume-after-release";
    const queued = `Queue survives release ${crypto.randomUUID()}`;
    const handoff = Promise.withResolvers<void>();
    add(
      mode,
      async (runtime) => {
        const tui = await runtime.pane("served", [runtime.dispatch, "codex"]);
        await runtime.thread("thread/start");
        await runtime.trust();
        const offset = runtime.wire.terminal.length;
        await tui.send("/new");
        const thread = await runtime.thread("thread/start", offset);
        await retainedTurn(runtime, tui, "seed before release");
        await waitUntilRegistered(rig, thread);
        const launch = runtime.record();
        const sqlite = join(launchDirectory(launch), "sqlite");
        const hold = Promise.withResolvers<void>();
        const active = runtime.model.turn("hold native turn", "", { hold: hold.promise });
        const held = `Host holds before release ${crypto.randomUUID()}`;
        const heldSignal = new AbortController();
        try {
          const storedSend = send(rig, thread, queued).then(
            (message) => ({ message, error: undefined }),
            (error: unknown) => ({ message: undefined, error })
          );
          await waitFor(
            "Dispatch Send reaches the paused native queue handoff",
            async () =>
              runtime.wire.backend.find(
                ({ direction, packet }) =>
                  direction === "client" &&
                  packet.method === "thread/queue/add" &&
                  JSON.stringify(packet.params).includes(queued)
              ),
            25_000
          );
          await tui.send(active.prompt);
          await waitFor("the active model request", async () => active.requests[0], 25_000);
          handoff.resolve();
          const submitted = await storedSend;
          if (!submitted.message) throw submitted.error;
          const stored = submitted.message;
          let settled = false;
          const heldRequest = fetch("http://localhost/queue", {
            unix: join(launch.directory, "relay.sock"),
            method: "POST",
            body: JSON.stringify({ thread, messageId: Bun.randomUUIDv7(), text: held }),
            signal: heldSignal.signal,
          }).then(
            (response) => {
              settled = true;
              return response.status;
            },
            () => {
              settled = true;
              return undefined;
            }
          );
          const row = await waitFor(
            "the dispatch Send's durable untaken private queue item",
            async () =>
              queueRows(sqlite, thread).find(({ payload_json }) => payload_json.includes(queued)),
            25_000
          );
          const id = row.id;
          requireCase(
            !(await hasTaken(runtime, thread, stored.id)) &&
              !runtime.rollout(thread).includes(queued),
            "Dispatch already recorded a take before the release"
          );
          writeFileSync(
            join(runtime.evidence, "private-queue-before-release.json"),
            JSON.stringify({ thread, send: stored.id, row })
          );
          const staged = await send(rig, thread, `PostToolUse stage ${crypto.randomUUID()}`);
          const waiting = join(runtime.pluginData, "codex-inbox", thread, "waiting");
          const stagedFile = await waitFor(
            "the native hook inbox holds the separate Dispatch Send",
            async () => {
              if (!existsSync(waiting)) return undefined;
              return readdirSync(waiting)
                .map((name) => join(waiting, name))
                .find((path) => readFileSync(path, "utf8").includes(staged.body));
            },
            25_000
          );
          const stagedRow = readFileSync(stagedFile, "utf8");
          requireCase(
            !settled &&
              !queueRows(sqlite, thread).some((row) => row.payload_json.includes(held)) &&
              !runtime.wire.backend.some(
                ({ packet }) =>
                  packet.method === "thread/queue/add" &&
                  JSON.stringify(packet.params).includes(held)
              ),
            "The host did not hold the queue handoff while the native turn was active"
          );
          if (killed) process.kill(launch.pid, "SIGKILL");
          else {
            const started = runtime.wire.backend.findLast(
              ({ packet }) =>
                packet.method === "turn/started" && fields(packet.params).threadId === thread
            );
            const turnId = text(fields(fields(started?.packet.params).turn).id);
            requireCase(turnId, "The held turn had no native turn ID");
            const answer = await runtime.rpc("turn/interrupt", { threadId: thread, turnId });
            requireCase(
              answer.error === undefined,
              `Cannot interrupt the held turn: ${JSON.stringify(answer.error)}`
            );
            const next = runtime.wire.terminal.length;
            await tui.send("/new");
            await runtime.thread("thread/start", next);
          }
          hold.resolve();
          heldSignal.abort();
          await heldRequest;
          await waitFor(
            "release of the native writer lock",
            async () =>
              runtime.run(
                [
                  "flock",
                  "--nonblock",
                  join(runtime.home, "thread-writer-locks", `${thread}.lock`),
                  "/bin/true",
                ],
                {},
                true
              ).status === 0 || undefined,
            25_000
          );
          if (!existsSync(stagedFile)) {
            await Bun.write(stagedFile, stagedRow, { createPath: true });
          }
          const plain = await runtime.pane("resumed", [
            runtime.codex,
            "--no-daemon",
            "resume",
            thread,
          ]);
          const turn = runtime.model.turn("plain resumed turn", planQuestion, {
            dispatch: true,
            envoy: true,
            shell: true,
          });
          const dispatchReceipt = await plainTurn(rig, runtime, plain, turn);
          requireCase(
            result(turn, "shell").includes(thread),
            "Plain Codex resumed a different thread"
          );
          const fresh = await send(rig, thread, `Fresh post-release Send ${crypto.randomUUID()}`);
          await Bun.sleep(12_000);
          const [storedAttempt, stagedAttempt, freshAttempt] = await Promise.all([
            attempt(rig, stored, thread),
            attempt(rig, staged, thread),
            attempt(rig, fresh, thread),
          ]);
          const [storedTaken, stagedTaken, freshTaken] = await Promise.all([
            hasTaken(runtime, thread, stored.id),
            hasTaken(runtime, thread, staged.id),
            hasTaken(runtime, thread, fresh.id),
          ]);
          const seen = runtime.rollout(thread) + plain.screen();
          const receipts = [
            { role: "private queue", send: stored.id, attempt: storedAttempt, taken: storedTaken },
            { role: "staged", send: staged.id, attempt: stagedAttempt, taken: stagedTaken },
            { role: "fresh", send: fresh.id, attempt: freshAttempt, taken: freshTaken },
          ] as const;
          const ordinaryQueue = queueRows(runtime.home, thread);
          writeFileSync(
            join(runtime.evidence, "staged-send-after-resume.json"),
            JSON.stringify({
              staged: staged.id,
              attempt: stagedAttempt,
              taken: stagedTaken,
              visible: seen.includes(staged.body),
            })
          );
          writeFileSync(
            join(runtime.evidence, "resume-send-outcomes.json"),
            JSON.stringify(receipts)
          );
          requireCase(
            !seen.includes(queued) &&
              !seen.includes(held) &&
              !seen.includes(fresh.body) &&
              seen.includes(staged.body) === control,
            "A waiting message entered the plain resumed thread"
          );
          requireCase(
            !storedTaken && !freshTaken && stagedTaken === control,
            `Wrong native take after plain resume: ${JSON.stringify(receipts.map(({ role, send, taken }) => ({ role, send, taken })))}`
          );
          requireCase(
            !ordinaryQueue.some(({ payload_json }) =>
              [queued, held, staged.body].some((marker) => payload_json.includes(marker))
            ),
            "An ordinary Codex queue exposed a session-only message"
          );
          const queueState = killed
            ? "launcher removed the private SQLite directory after disconnect"
            : "ordinary queue isolated from the session";
          if (killed)
            requireCase(
              !existsSync(sqlite),
              "The disconnected launcher kept its private SQLite directory"
            );
          assertPlainResumeReceipts(
            receipts,
            control ? "control" : deferredResumeDisposition(mode) ? "blocked" : "required"
          );
          return `thread=${thread} send=${stored.id} queue=${id} staged=${staged.id} staged-taken=${stagedTaken} dispatch-states=${receipts.map(({ attempt }) => text(attempt.state)).join(",")} (${queueState})${killed ? "" : " thread_unload_delay_secs=1"} ${dispatchReceipt}`;
        } finally {
          heldSignal.abort();
          handoff.resolve();
          hold.resolve();
        }
      },
      {
        ...(!killed ? { config: ["thread_unload_delay_secs = 1"] } : {}),
        pause: ({ route, direction, packet }) =>
          route === "backend" &&
          direction === "client" &&
          packet.method === "thread/queue/add" &&
          JSON.stringify(packet.params).includes(queued)
            ? handoff.promise
            : undefined,
        ...(control
          ? {
              control: {
                target: "tool-hook",
                changes: [
                  {
                    source: "packages/claude-envoy/hooks/codex-tool-hook.ts",
                    find: "!(await codexWorkerAdmitted(process.env, sessionId))",
                    replace: "false",
                  },
                  {
                    source: "packages/claude-envoy/hooks/codex-tool-hook.ts",
                    find: "if (launch === undefined && parent === undefined) return",
                    replace: "",
                  },
                ],
              },
            }
          : {}),
      }
    );
  }

  for (const control of [false, true])
    add(
      control ? "control-queue-second-client" : "successful-send-one-connection",
      async (runtime) => {
        const tui = await runtime.pane("served", [runtime.dispatch, "codex"]);
        await runtime.thread("thread/start");
        await runtime.trust();
        const offset = runtime.wire.terminal.length;
        await tui.send("/new");
        const thread = await runtime.thread("thread/start", offset);
        await retainedTurn(runtime, tui, "live Send readiness");
        await waitUntilRegistered(rig, thread);
        const live = observeLive(rig, thread, runtime.evidence);
        try {
          const taken = await sendAndTake(rig, runtime, thread, tui, live, control);
          return `thread=${thread} send=${taken.id} queue=${taken.queueId}`;
        } finally {
          live.close();
        }
      },
      control ? { control: secondQueueClient } : {}
    );

  {
    let target: string | undefined;
    const paused = Promise.withResolvers<WireRow>();
    const release = Promise.withResolvers<void>();
    add(
      "managed-policy-during-admission",
      async (runtime) => {
        const managed = join(runtime.managed, "managed_config.toml");
        try {
          const tui = await runtime.pane("served", [runtime.dispatch, "codex"]);
          await runtime.thread("thread/start");
          await runtime.trust();
          const first = runtime.wire.terminal.length;
          await tui.send("/new");
          const thread = await runtime.thread("thread/start", first);
          await retainedTurn(runtime, tui, "admitted cold-resume target");
          const next = runtime.wire.terminal.length;
          await tui.send("/new");
          requireCase(
            (await runtime.thread("thread/start", next)) !== thread,
            "The terminal kept the resume target attached"
          );
          const unsubscribed = await runtime.rpc("thread/unsubscribe", { threadId: thread });
          requireCase(!unsubscribed.error, "The cold-resume target could not be unsubscribed");
          await waitFor(
            "the native cold-resume target to unload",
            async () => {
              const ids = fields((await runtime.rpc("thread/loaded/list")).result).data;
              requireCase(Array.isArray(ids), "The native loaded-thread list is missing");
              return !ids.includes(thread) || undefined;
            },
            25_000
          );
          const launch = runtime.record();
          requireCase(
            runtime.mark(thread, launch) === "admitted",
            "The cold target did not start admitted"
          );
          target = thread;
          const resume = runtime.rpc("thread/resume", { threadId: thread, cwd: runtime.cwd });
          const held = await Promise.race([
            paused.promise,
            resume.then(() => {
              throw new Error("The cold resume bypassed the native load barrier");
            }),
          ]);
          const readGate = async () => {
            const response = await fetch("http://localhost/side-question", {
              method: "POST",
              unix: join(launch.directory, "relay.sock"),
              body: JSON.stringify({ thread }),
              signal: AbortSignal.timeout(2_000),
            });
            return {
              mark: runtime.mark(thread, launch),
              status: response.status,
              body: await response.text(),
            };
          };
          const before = await readGate();
          writeFileSync(
            managed,
            "[tools.experimental_request_user_input]\nenabled = true\n[features]\nsend_message_to_user_async = true\n"
          );
          const after = await readGate();
          release.resolve();
          const resumed = await resume;
          requireCase(
            text(fields(fields(resumed.result).thread).id) === thread,
            "The native server resumed a different thread"
          );
          const final = runtime.mark(thread, launch);
          writeFileSync(
            join(runtime.evidence, "admission-checking.json"),
            JSON.stringify({ thread, held: held.sequence, before, after, final })
          );
          requireCase(
            [before, after].every(
              (check) => check.mark === "checking" && check.status === 409 && check.body === refusal
            ) && final === "refused",
            "Dispatch admitted the cold target during the managed policy change"
          );
          requireCase(
            runtime.wire.backend.some(
              ({ direction, sequence, packet }) =>
                direction === "server" &&
                sequence > held.sequence &&
                JSON.stringify(fields(packet.result).layers ?? []).includes(
                  "/etc/codex/managed_config.toml"
                )
            ),
            "The native post-load configuration read did not see the changed policy"
          );
          const turn = runtime.model.turn("managed policy while admission is checking", "", {
            dispatch: true,
            shell: true,
          });
          const response = await runtime.rpc("turn/start", {
            threadId: thread,
            collaborationMode: {
              mode: "plan",
              settings: {
                model: liteModel,
                reasoning_effort: "medium",
                developer_instructions: null,
              },
            },
            input: [{ type: "text", text: turn.prompt, text_elements: [] }],
          });
          const turnId = text(fields(fields(response.result).turn).id);
          requireCase(turnId, "The native cold-resumed turn did not start");
          await waitFor(
            "the native cold-resumed turn to finish",
            async () =>
              runtime.wire.backend.find(
                ({ direction, packet }) =>
                  direction === "server" &&
                  packet.method === "turn/completed" &&
                  fields(packet.params).threadId === thread &&
                  fields(fields(packet.params).turn).id === turnId
              ),
            35_000
          );
          assertOffer(turn, nativeTools);
          requireCase(
            ["dispatch", "shell"].every((route) => result(turn, route).includes(refusal)),
            "A Dispatch request passed after the cold resume was refused"
          );
          return `thread=${thread} checking-before=409 checking-after=409 final=refused native-tools=${nativeTools.join(",")} ${await inbox(rig, turn.ask, false)}`;
        } finally {
          release.resolve();
          rmSync(managed, { force: true });
        }
      },
      {
        overlay: true,
        config: ["thread_unload_delay_secs = 1"],
        pause(row) {
          if (
            target &&
            row.route === "backend" &&
            row.direction === "client" &&
            row.packet.method === "thread/resume" &&
            fields(row.packet.params).threadId === target
          ) {
            paused.resolve(row);
            return release.promise;
          }
        },
      }
    );
  }

  for (const mode of [
    "cold-resume-takes-back-queue",
    "control-cold-resume-keeps-queue",
    "control-private-sqlite",
    "control-sqlite-requirement",
  ] as const) {
    const marker = `Durable Send ${crypto.randomUUID()}`;
    const release = Promise.withResolvers<void>();
    let atResume: (() => void) | undefined;
    const takeBack = mode.startsWith("cold-") || mode.startsWith("control-cold-");
    const control = mode !== "cold-resume-takes-back-queue";
    const sharedRequirement = mode === "control-sqlite-requirement";
    add(
      mode,
      async (runtime) => {
        try {
          if (sharedRequirement)
            writeFileSync(
              join(runtime.managed, "requirements.toml"),
              `sqlite_home = ${JSON.stringify(runtime.home)}\n`
            );
          const tui = await runtime.pane("served", [runtime.dispatch, "codex"]);
          await runtime.thread("thread/start");
          await runtime.trust();
          const start = runtime.wire.terminal.length;
          await tui.send("/new");
          const thread = await runtime.thread("thread/start", start);
          await retainedTurn(runtime, tui, "admitted Send target");
          await waitUntilRegistered(rig, thread);
          const launch = runtime.record();
          const sqlite = takeBack ? join(launchDirectory(launch), "sqlite") : runtime.home;
          const message = await send(rig, thread, marker);
          const call = await waitFor(
            "the host handed the actual Dispatch Send to Codex",
            async () =>
              runtime.wire.backend.find(
                ({ direction, packet }) =>
                  direction === "client" &&
                  packet.method === "thread/queue/add" &&
                  JSON.stringify(packet.params).includes(marker)
              ),
            30_000
          );
          const offset = runtime.wire.terminal.length;
          await tui.send("/new");
          requireCase(
            (await runtime.thread("thread/start", offset)) !== thread,
            "The terminal did not move off the queued thread"
          );
          const unsubscribed = await runtime.rpc("thread/unsubscribe", { threadId: thread });
          requireCase(
            unsubscribed.error === undefined &&
              ["unsubscribed", "notSubscribed"].includes(text(fields(unsubscribed.result).status)),
            `Cannot unsubscribe the thread: ${JSON.stringify(unsubscribed.error)}`
          );
          await waitFor(
            "the thread to be unloaded by the app server",
            async () => {
              const loaded = await runtime.rpc("thread/loaded/list");
              const ids = fields(loaded.result).data;
              requireCase(
                Array.isArray(ids),
                "The native server did not return its loaded-thread list"
              );
              return !ids.includes(thread) || undefined;
            },
            22_000
          );
          release.resolve();
          const queued = await waitFor(
            "an untaken Dispatch row in SQLite",
            async () => queueRows(sqlite, thread).find((row) => row.payload_json.includes(marker)),
            30_000
          );
          requireCase(
            !runtime.rollout(thread).includes(marker) &&
              !(await hasTaken(runtime, thread, message.id)),
            "Dispatch had already taken the row before the test action"
          );
          if (takeBack) {
            writeFileSync(
              join(runtime.managed, "managed_config.toml"),
              "[tools.experimental_request_user_input]\nenabled = true\n"
            );
            let checked = false;
            let hadRow = false;
            atResume = () => {
              checked = true;
              hadRow = queueRows(sqlite, thread).some(({ id }) => id === queued.id);
            };
            const resumed = await runtime.rpc("thread/resume", {
              threadId: thread,
              cwd: runtime.cwd,
            });
            requireCase(
              text(fields(fields(resumed.result).thread).id) === thread &&
                checked &&
                hadRow === control,
              "Wrong queue contents when a cold resume reached Codex"
            );
            requireCase(
              runtime.mark(thread) === "refused",
              "The changed managed setting did not refuse the cold-resumed thread"
            );
            const removed = runtime.wire.backend.find(
              ({ direction, packet, sequence }) =>
                direction === "client" &&
                sequence > call.sequence &&
                packet.method === "thread/queue/delete" &&
                fields(packet.params).queuedSubmissionId === queued.id
            );
            requireCase(
              Boolean(removed) !== control,
              "The host used the wrong queue take-back path"
            );
            const turn = runtime.model.turn("the cold resume still runs", "", {});
            const reply = await runtime.rpc("turn/start", {
              threadId: thread,
              input: [{ type: "text", text: turn.prompt, text_elements: [] }],
            });
            requireCase(
              reply.error === undefined,
              "The cold resumed thread failed to run a model turn"
            );
            await waitFor("the cold-resumed model request", async () => turn.requests[0], 30_000);
            if (control)
              await waitFor(
                "Codex takes the row the host left queued",
                async () => runtime.rollout(thread).includes(marker) || undefined,
                30_000
              );
            else
              requireCase(
                !runtime.rollout(thread).includes(marker) &&
                  !(await hasTaken(runtime, thread, message.id)),
                "The refused cold resume took the Send"
              );
          } else {
            if (sharedRequirement) assertSharedSqliteRequirement(runtime, launch);
            else assertOpenQueue(launch, sqlite);
            process.kill(launch.pid, "SIGKILL");
            const plain = await runtime.pane("plain", [
              runtime.codex,
              "--no-daemon",
              "resume",
              thread,
            ]);
            await waitFor(
              "the plain resume consumes the marked shared queue row",
              async () =>
                (plain.screen().includes(marker) && runtime.rollout(thread).includes(marker)) ||
                undefined,
              45_000
            );
          }
          return `thread=${thread} send=${message.id} queue=${queued.id} thread_unload_delay_secs=1`;
        } finally {
          release.resolve();
        }
      },
      {
        overlay: true,
        config: ["thread_unload_delay_secs = 1"],
        shareDefaultSqlite: mode === "control-private-sqlite",
        ...(mode === "control-cold-resume-keeps-queue"
          ? {
              control: {
                target: "launcher",
                changes: [
                  {
                    source: relaySource,
                    find: "if (source !== undefined) await reclaim(source);",
                    replace: "",
                  },
                ],
              },
            }
          : sharedRequirement
            ? { control: checkConfig }
            : {}),
        pause: ({ route, direction, packet }) => {
          if (route !== "backend" || direction !== "client") return undefined;
          if (packet.method === "thread/resume") atResume?.();
          if (
            packet.method === "thread/queue/add" &&
            JSON.stringify(packet.params).includes(marker)
          )
            return release.promise;
          return undefined;
        },
      }
    );
  }

  for (const control of [false, true])
    add(
      control ? "control-host-queue-for-refused-thread" : "host-holds-queue-for-refused-thread",
      async (runtime) => {
        writeFileSync(
          join(runtime.managed, "managed_config.toml"),
          "[tools.experimental_request_user_input]\nenabled = true\n"
        );
        const tui = await runtime.pane("served", [runtime.dispatch, "codex"]);
        const thread = await runtime.thread("thread/start");
        const seed = runtime.model.turn("refused thread remains usable", "", {});
        await runtime.play(tui, seed, false);
        requireCase(
          runtime.mark(thread) === "refused",
          "The host-hold fixture did not load a refused thread"
        );
        const launch = runtime.record();
        const marker = `Refused queue handoff ${crypto.randomUUID()}`;
        const messageId = Bun.randomUUIDv7();
        const delivery = await fetch("http://localhost/queue", {
          unix: join(launch.directory, "relay.sock"),
          method: "POST",
          body: JSON.stringify({ thread, messageId, text: marker }),
          signal: AbortSignal.timeout(20_000),
        });
        requireCase(
          delivery.status === (control ? 204 : 409),
          `The queue handoff returned HTTP ${delivery.status}: ${await delivery.text()}`
        );
        if (control)
          await waitFor(
            "the unguarded handoff to reach the refused thread",
            async () =>
              (tui.screen().includes(marker) && runtime.rollout(thread).includes(marker)) ||
              undefined,
            25_000
          );
        const queued = runtime.wire.backend.some(
          ({ direction, packet }) =>
            direction === "client" &&
            packet.method === "thread/queue/add" &&
            fields(packet.params).clientUserMessageId === messageId
        );
        requireCase(
          queued === control && runtime.rollout(thread).includes(marker) === control,
          "The refused thread had the wrong native queue outcome"
        );
        return `thread=${thread} queue-request=${messageId} relay=${delivery.status}`;
      },
      {
        overlay: true,
        ...(control
          ? {
              control: {
                target: "launcher",
                changes: [
                  {
                    source: relaySource,
                    find: "if (thread?.admitted !== true || refused.has(id))",
                    replace:
                      'if (thread === undefined || (path !== "/queue" && (thread.admitted !== true || refused.has(id))))',
                  },
                  {
                    source: relaySource,
                    find: "if (flushing.has(id) || reloading.has(id) || refused.has(id) || stopped)",
                    replace: "if (flushing.has(id) || reloading.has(id) || stopped)",
                  },
                  {
                    source: relaySource,
                    find: 'if (thread?.admitted !== true || thread.status !== "idle" || !entries?.length)',
                    replace: 'if (thread?.status !== "idle" || !entries?.length)',
                  },
                  {
                    source: relaySource,
                    find: "        refused.has(id) ||\n        stopped ||",
                    replace: "        stopped ||",
                  },
                ],
              },
            }
          : {}),
      }
    );

  for (const control of [false, true])
    add(
      control ? "control-standby-admission" : "delivery-standby-admission",
      async (runtime) => {
        const tui = await runtime.pane("served", [runtime.dispatch, "codex"]);
        const thread = await runtime.thread("thread/start");
        requireCase(
          (await retainedTurn(runtime, tui, "registered thread for standby")) === thread,
          "The standby Send target was not the initial thread"
        );
        await waitUntilRegistered(rig, thread);
        const launch = runtime.record();
        const owners = join(runtime.pluginData, "codex-servers", String(launch.pid));
        const entries = () =>
          existsSync(owners)
            ? readdirSync(owners)
                .filter((name) => /^\d+\.json$/u.test(name))
                .flatMap((name) => {
                  try {
                    return [fields(JSON.parse(readFileSync(join(owners, name), "utf8")))];
                  } catch (error) {
                    if (hasErrnoCode(error, "ENOENT")) return [];
                    throw error;
                  }
                })
            : [];
        const electionLog = join(runtime.evidence, "standby-election.jsonl");
        const path = codexStandbyLogFile(owners);
        const election = async (phase: "before" | "after") => {
          const owner = await acceptingCodexOwner(owners);
          const rows = entries();
          appendFileSync(electionLog, `${JSON.stringify({ phase, owner, rows })}\n`);
          return { owner, rows };
        };
        try {
          const previous = await waitFor(
            "the elected MCP owner and a separate standby",
            async () => {
              const { owner, rows } = await election("before");
              return owner &&
                owner.standby !== true &&
                rows.some(
                  (row) =>
                    row.standby === true &&
                    typeof row.pid === "number" &&
                    existsSync(`/proc/${row.pid}/cmdline`)
                )
                ? owner
                : undefined;
            },
            30_000
          );
          const command = readFileSync(`/proc/${previous.pid}/cmdline`, "utf8");
          requireCase(
            command.includes("envoy-channel") && !command.includes("--codex-standby"),
            "The elected MCP owner has no native channel process"
          );
          process.kill(previous.pid, "SIGTERM");
          appendFileSync(
            electionLog,
            `${JSON.stringify({ phase: "signalled", pid: previous.pid, signal: "SIGTERM" })}\n`
          );
          await waitFor(
            `elected MCP owner ${previous.pid} to exit after SIGTERM`,
            async () => !existsSync(`/proc/${previous.pid}`) || undefined,
            30_000
          );
          const successor = await waitFor(
            "a standby to be elected and accept delivery",
            async () => {
              const { owner } = await election("after");
              return owner?.standby === true && owner.pid !== previous.pid ? owner : undefined;
            },
            20_000
          );
          requireCase(
            readFileSync(`/proc/${successor.pid}/cmdline`, "utf8").includes("--codex-standby"),
            "The elected successor is not a native standby process"
          );
          const working = await sendAndTake(rig, runtime, thread, tui);
          const receiver = await waitUntilRegistered(rig, thread);
          const receiverId = text(receiver.client_instance_id);
          requireCase(receiverId, "The admitted standby receiver has no client instance ID");
          writeFileSync(join(launch.directory, thread), "refused");
          if (!control) {
            await waitFor(
              `standby to withdraw receiver ${receiverId} for ${thread}`,
              async () => (await codexReceiver(rig, thread)) === undefined || undefined,
              15_000
            );
          }
          requireCase(
            (await acceptingCodexOwner(owners))?.pid === successor.pid,
            "The elected standby changed while applying the refused mark"
          );
          const refused = await send(
            rig,
            thread,
            `Standby refused Send ${crypto.randomUUID()}`,
            "steer",
            { connectedOnly: true }
          );
          const row = await waitFor(
            `the connected-only Send ${refused.id} to settle`,
            async () => {
              const state = await attempt(rig, refused, thread);
              return state.state === "sent" || state.state === "failed" ? state : undefined;
            },
            45_000
          );
          const receiverAfter = await codexReceiver(rig, thread);
          writeFileSync(
            join(runtime.evidence, "standby-refused-send.json"),
            JSON.stringify({
              receiverId,
              receiverAfter: receiverAfter ?? null,
              send: refused.id,
              connectedOnly: true,
              row,
            })
          );
          if (control) {
            requireCase(
              row.state === "sent" && receiverAfter?.client_instance_id === receiverId,
              "The standby control did not keep the elected receiver and deliver its Send"
            );
            await waitFor(
              "the standby control's native take",
              async () => (await hasTaken(runtime, thread, refused.id)) || undefined,
              20_000
            );
          } else {
            requireCase(
              !receiverAfter &&
                row.state === "failed" &&
                row.error === "the session is stopped" &&
                !row.accepted_at &&
                !row.envelope_id,
              `Dispatch did not refuse the connected-only Send for withdrawn receiver ${receiverId}: ${JSON.stringify(row)}`
            );
          }
          requireCase(
            (await hasTaken(runtime, thread, refused.id)) === control &&
              runtime.rollout(thread).includes(refused.body) === control,
            "Wrong standby delivery outcome on the refused thread"
          );
          const queued = runtime.wire.backend.some(
            ({ direction, packet }) =>
              direction === "client" &&
              packet.method === "thread/queue/add" &&
              JSON.stringify(packet.params).includes(refused.body)
          );
          requireCase(
            queued === control,
            "The standby sent the wrong native queue traffic for the refused thread"
          );
          return `elected-mcp=${previous.pid} signalled=${previous.pid} signal=SIGTERM standby=${successor.pid} admitted=${working.id} receiver=${receiverId} registration=${receiverAfter ? "retained" : "withdrawn"} connected_only=true refused-thread-send=${refused.id} taken=${control} delivery=${text(row.state)}${row.error ? ` error=${JSON.stringify(row.error)}` : ""}`;
        } finally {
          if (existsSync(path))
            writeFileSync(join(runtime.evidence, "standby.log"), readFileSync(path));
        }
      },
      control
        ? {
            control: {
              target: "channel",
              changes: [
                {
                  source: channelSource,
                  find: "codexThreadAdmission(codexLaunchForPid(codexPid, process.env), record.session_id)",
                  replace:
                    'process.argv[2] === "--codex-standby" ? "admitted" : codexThreadAdmission(codexLaunchForPid(codexPid, process.env), record.session_id)',
                },
                {
                  source: channelSource,
                  find: 'codexThreadAdmission(launch, thread) === "refused"',
                  replace:
                    '(standbyFor === undefined && codexThreadAdmission(launch, thread) === "refused")',
                },
                {
                  source: channelSource,
                  find: "!codexThreadAdmitted(launch, thread)) continue",
                  replace:
                    "(standbyFor === undefined && !codexThreadAdmitted(launch, thread))) continue",
                },
                {
                  source: channelSource,
                  find: "return codexThreadAdmitted(launch, record.session_id) ? launch : undefined",
                  replace:
                    'return process.argv[2] === "--codex-standby" || codexThreadAdmitted(launch, record.session_id) ? launch : undefined',
                },
              ],
            },
          }
        : {}
    );

  const removeSideCheck = {
    source: "packages/claude-envoy/src/codex/codex-cli.ts",
    find: "!(await codexConfigurationAdmitted(call, cwd, catalog, null))",
    replace: "false",
  };
  for (const mode of [
    "side-question",
    "control-side-catalog",
    "side-question-managed-catalog",
    "control-side-managed-catalog",
  ] as const)
    add(
      mode,
      async (runtime) => {
        const tui = await runtime.pane("served", [runtime.dispatch, "codex"]);
        await runtime.thread("thread/start");
        await runtime.trust();
        const offset = runtime.wire.terminal.length;
        await tui.send("/new");
        const thread = await runtime.thread("thread/start", offset);
        await retainedTurn(runtime, tui, "ready for side question");
        await waitUntilRegistered(rig, thread);
        const managed = mode.endsWith("managed-catalog");
        const control = mode.startsWith("control-");
        const late = managed ? changePolicyAtSideStart(runtime) : undefined;
        try {
          const side = runtime.model.turn("scripted side question", asyncMessage, {});
          const question = await send(rig, thread, side.prompt, "btw");
          if (managed && !control) {
            const refused = await waitFor(
              "the side-question policy refusal",
              async () => {
                const row = await attempt(rig, question, thread);
                if (row.state === "failed" || row.reply_id) return row;
              },
              40_000
            );
            const pid = late?.pid();
            writeFileSync(
              join(runtime.evidence, "side-refusal.json"),
              JSON.stringify({
                send: question.id,
                pid,
                refused,
                modelRequests: side.requests.length,
              })
            );
            requireCase(
              pid &&
                refused.state === "failed" &&
                refused.error === refusal &&
                !side.requests.length &&
                !refused.reply_id,
              `The side app server did not refuse the late policy before its first model request: ${JSON.stringify(refused)}`
            );
            return `trigger=btw send=${question.id} side-pid=${pid} delivery=failed model-requests=0 refusal=${JSON.stringify(refused.error)}`;
          }
          const receipt = await waitFor(
            "Dispatch side reply",
            async () => {
              const row = await attempt(rig, question, thread);
              requireCase(
                row.state !== "failed",
                `The side question was refused: ${text(row.error)}`
              );
              return typeof row.reply_id === "string" ? row : undefined;
            },
            50_000
          );
          const expected = control ? (managed ? nativeTools : [asyncMessage]) : [];
          assertOffer(side, expected);
          const forkIds = new Set(
            side.requests.map(({ body }) =>
              text(fields(body.client_metadata).session_id ?? body.prompt_cache_key)
            )
          );
          const [forkId] = forkIds;
          requireCase(
            forkId && forkId !== thread && forkIds.size === 1,
            "The side model requests did not belong to a separate native fork"
          );
          requireCase(
            result(side, "native"),
            "The side model did not receive its native call result"
          );
          const replyId = text(receipt.reply_id);
          const answer = await fetch(`${rig.stack.url}/api/v1/messages/${replyId}`, {
            headers: { "X-Dispatch-User": rig.stack.person },
            signal: AbortSignal.timeout(15_000),
          });
          requireCase(answer.ok, "Dispatch side reply was unreadable");
          const conversation = fields(await answer.json());
          const reply = blocks(conversation.replies).find(({ id }) => id === replyId);
          requireCase(
            reply?.in_reply_to === question.id && fields(reply.author).id === thread,
            `Dispatch conversation did not contain its side reply ${replyId}`
          );
          const body = text(reply.body);
          const pid = late?.pid();
          writeFileSync(
            join(runtime.evidence, "side-reply.json"),
            JSON.stringify({
              trigger: "btw",
              send: question.id,
              replyId,
              body,
              forkId,
              pid,
              toolOffers: expected,
            })
          );
          requireCase(
            body.includes(side.finish) && body.includes(side.question) === control,
            `Side reply ${replyId} carried ${JSON.stringify(body)}`
          );
          return `trigger=btw send=${question.id} reply=${replyId} side-thread=${forkId} model-requests=${side.requests.length} native-tools=${expected.join(",") || "none"}`;
        } finally {
          late?.restore();
        }
      },
      mode === "control-side-catalog"
        ? {
            control: {
              target: "channel",
              changes: [
                removeSideCheck,
                {
                  source: "packages/claude-envoy/src/codex/codex-cli.ts",
                  find: '...codexConfigArgs(catalog), "app-server"',
                  replace: '...codexConfigArgs(catalog).slice(0, -2), "app-server"',
                },
              ],
            },
          }
        : mode.endsWith("managed-catalog")
          ? {
              overlay: true,
              ...(mode.startsWith("control-")
                ? {
                    control: { target: "channel", changes: [removeSideCheck] },
                  }
                : {}),
            }
          : {}
    );
  return cases;
}
