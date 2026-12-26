import { randomUUID } from "node:crypto";
import { mkdir, readdir, readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { daemonContract } from "@legion/contracts/daemon-contract";
import { LegionHealthResponse } from "@legion/contracts/legion-api";
import {
  type Block,
  type Cleanup,
  deleteRelayCapturingStreams,
  deliveryFor,
  type Interactive,
  messageStream,
  ompNatsGuard,
  ompRoot,
  type Request,
  type Rpc,
  sendRelayFrame,
  serveStandin,
  spawnInteractive,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { endsWhole, type Writer, writtenLines } from "@legion/test-fixtures/transcript-lines";
import { until } from "@legion/test-fixtures/wait";
import { connect, headers as natsHeaders, StringCodec } from "nats";
import { z } from "zod";
import pkg from "../package.json";

const { setup } = ompNatsGuard();

const START_COMMAND = "/legion-controller-start";

const CONTROLLER_ARGS = [
  "--append-system-prompt",
  "You are the stand-in Legion controller.",
  START_COMMAND,
] as const;

const PROJECT = "legion";
const SLACK_CHANNEL = "C0CONTROLLER";
const SLACK_TEAM = "T0LEGION";

const CONTROLLER_EXTENSIONS = [
  path.resolve(import.meta.dir, "../../pi-envoy/extensions/envoy.ts"),
  path.resolve(import.meta.dir, "../extensions/legion.ts"),
];

const WAKE_ONE = "1 Envoy message above arrived with no turn to read it";

const BUSY = "Working…";

const COLUMNS = 200;

const BUSY_FIRST_DELAY_MS = 100;

const COLD_PANE_GUARD_MS = 300_000;

interface ControllerFixture {
  readonly cleanup: Cleanup;
}

type FixtureArgs<T extends unknown[]> = T extends [ControllerFixture, ...infer Args] ? Args : never;

function createControllerFixture() {
  const fixture: ControllerFixture = { cleanup: [] };
  return {
    cleanup: fixture.cleanup,
    startController: (...args: FixtureArgs<Parameters<typeof startController>>) =>
      startController(fixture, ...args),
    startDaemonController: (...args: FixtureArgs<Parameters<typeof startDaemonController>>) =>
      startDaemonController(fixture, ...args),
    controllerInbound: (nats: string) => controllerInbound(fixture, nats),
  };
}

interface Turn {
  readonly request: Request;
  reply(text: string): void;
  replyBlocks(blocks: readonly Block[]): void;
}

const MessageEntrySchema = z.object({
  type: z.literal("message"),
  message: z.looseObject({
    role: z.string(),
    stopReason: z.string().optional(),
    errorMessage: z.string().optional(),
  }),
});
type MessageEntry = z.infer<typeof MessageEntrySchema>;

async function transcriptText(sessions: string): Promise<string> {
  const files = (await readdir(sessions, { recursive: true })).filter((file) =>
    file.endsWith(".jsonl")
  );
  if (files.length === 0) return "";
  if (files.length !== 1) throw new Error(`want one transcript under ${sessions}, found ${files}`);
  return await readFile(path.join(sessions, files[0] ?? ""), "utf8");
}

async function transcriptLines(sessions: string, writer: Writer): Promise<string[]> {
  return writtenLines(await transcriptText(sessions), writer);
}

async function transcriptMessages(sessions: string, writer: Writer): Promise<MessageEntry[]> {
  return (await transcriptLines(sessions, writer)).flatMap((line) => {
    const entry = MessageEntrySchema.safeParse(JSON.parse(line));
    return entry.success ? [entry.data] : [];
  });
}

interface ControllerSession {
  readonly terminal: Interactive;
  readonly turns: readonly Turn[];
  nextTurn(what: string): Promise<Turn>;
  transcriptLines(): Promise<string[]>;
  transcriptWhole(): Promise<void>;
  messages(): Promise<MessageEntry[]>;
  until<T>(what: string, probe: () => T | undefined | Promise<T | undefined>): Promise<T>;
  shows(what: string, ...texts: readonly string[]): Promise<void>;
}

interface Hold {
  reached(): boolean;
  release(): void;
  wait(): Promise<void>;
}

function newHold(): Hold {
  let reached = false;
  const released = Promise.withResolvers<void>();
  return {
    reached: () => reached,
    release: () => released.resolve(),
    wait() {
      reached = true;
      return released.promise;
    },
  };
}

const STARTUP_HOLD_ROUTE = "/test/startup-hold";

const STARTUP_HOLD_EXTENSION = `export default function startupHold(pi) {
  pi.on("session_start", async () => {
    await fetch(process.env.LEGION_TEST_STARTUP_HOLD_URL);
  });
}
`;

const INPUT_READY_COMMAND = "/test-controller-input-ready";
const INPUT_READY_NOTICE = "Controller fixture: terminal input ready";
const INPUT_READY_EXTENSION = `export default function inputReady(pi) {
  pi.registerCommand(${JSON.stringify(INPUT_READY_COMMAND.slice(1))}, {
    handler: async (_, ctx) => ctx.ui.notify(${JSON.stringify(INPUT_READY_NOTICE)}, "info"),
  });
}
`;

interface StandinHooks {
  readonly waitForInputReady?: true;
  readonly register?: (body: Record<string, unknown>) => Response | Promise<Response>;
  readonly onRoleClaim?: (sid: string) => void;
  readonly roleSetBusy?: () => boolean;
  readonly fault?: () => Error | undefined;
  readonly onListener?: (sid: string) => void;
  readonly keybindings?: string;
  readonly config?: readonly string[];
  readonly startupHold?: Hold;
  readonly ready?: Hold;
  readonly onRegistration?: (sid: string, topics: readonly string[]) => Response | undefined;
  readonly onUnsubscribe?: (topics: readonly string[]) => void;
  readonly roleHeldBy?: () => string | undefined;
  readonly listener?: (
    url: URL,
    body: Record<string, unknown>
  ) => Response | Promise<Response> | undefined;
}

interface ControllerStandin {
  readonly binary: string;
  readonly nats: string;
  readonly root: string;
  readonly home: string;
  readonly workspace: string;
  readonly sessions: string;
  readonly state: string;
  readonly base: string;
  readonly turns: Turn[];
}

async function serveController(
  fixture: ControllerFixture,
  stateFixture: string,
  hooks: StandinHooks
): Promise<ControllerStandin> {
  const { cleanup } = fixture;
  const { binary, nats } = setup();
  const { root, home, workspace, sessions } = await ompRoot(
    binary,
    "controller-start-omp-",
    cleanup
  );
  const fixtures = path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api");
  const daemonState: unknown = JSON.parse(
    await readFile(path.join(fixtures, stateFixture), "utf8")
  );
  const served = z
    .looseObject({ daemon: z.looseObject({ project: z.string() }) })
    .parse(daemonState);
  const health = LegionHealthResponse.parse({ status: "ok", project: served.daemon.project });
  const registered = z
    .looseObject({ claimToken: z.string() })
    .parse(JSON.parse(await readFile(path.join(fixtures, "register-controller.json"), "utf8")));
  const state = path.join(root, "state");
  await mkdir(state, { recursive: true, mode: 0o700 });

  const turns: Turn[] = [];
  let roleHolder = "";
  let grants = 0;
  const { base } = serveStandin(cleanup, async (url, body) => {
    if (url.pathname === "/anthropic/v1/messages") {
      const index = turns.length;
      const answer = Promise.withResolvers<string>();
      turns.push({
        request: { path: url.pathname, body },
        reply: (text) => answer.resolve(messageStream([{ type: "text", text }], `msg_${index}`)),
        replyBlocks: (blocks) => answer.resolve(messageStream(blocks, `msg_${index}`)),
      });
      return new Response(await answer.promise, {
        headers: { "content-type": "text/event-stream" },
      });
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === STARTUP_HOLD_ROUTE) {
      await hooks.startupHold?.wait();
      return new Response(null, { status: 204 });
    }
    if (url.pathname === "/healthz") {
      return Response.json(health, {
        headers: { "Legion-Daemon-Contract": String(daemonContract(pkg, import.meta.dir)) },
      });
    }
    if (url.pathname === "/legion/v1/state") return Response.json(daemonState);
    if (url.pathname === "/legion/v1/claims/register") {
      return hooks.register?.(body) ?? Response.json(registered);
    }
    if (url.pathname === "/legion/v1/claims/ready") {
      await hooks.ready?.wait();
      return new Response(null, { status: 204 });
    }
    if (url.pathname === "/legion/v1/grants") {
      grants += 1;
      return Response.json({
        grantId: `controller-start-grant-${grants}`,
        expiresAt: "2099-01-01T00:00:00Z",
      });
    }
    if (url.pathname.startsWith("/legion/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    if (url.pathname.startsWith("/api/")) return new Response("unavailable", { status: 503 });
    if (!url.pathname.startsWith("/v1/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    const sid = typeof body.session_id === "string" ? body.session_id : "";
    hooks.onListener?.(sid);
    const answered = await hooks.listener?.(url, body);
    if (answered !== undefined) return answered;
    const otherHolder = hooks.roleHeldBy?.();
    if (
      url.pathname === "/v1/roles/set" &&
      body.role === registered.claimToken &&
      hooks.roleSetBusy?.()
    ) {
      return Response.json(
        {
          error:
            "envoy: the takeover record of this claim did not store, so the claim was not written",
        },
        { status: 503, headers: { "Retry-After": "1" } }
      );
    }
    if (url.pathname === "/v1/roles/set") {
      if (otherHolder !== undefined && body.role === registered.claimToken) {
        return Response.json(
          {
            error: `role ${registered.claimToken} is held by ${otherHolder}`,
            role: body.role,
            holder: otherHolder,
          },
          { status: 409 }
        );
      }
      if (body.role === registered.claimToken && roleHolder === "") {
        setImmediate(() => hooks.onRoleClaim?.(sid));
      }
      roleHolder = sid;
    }
    const topics = Array.isArray(body.topics)
      ? body.topics.filter((topic): topic is string => typeof topic === "string")
      : [];
    if (url.pathname === "/v1/interests/unsubscribe") hooks.onUnsubscribe?.(topics);
    if (url.pathname === "/v1/interests/subscribe") {
      const answer = hooks.onRegistration?.(sid, topics);
      if (answer !== undefined) return answer;
    }
    if (url.pathname === `/v1/roles/${registered.claimToken}`) {
      return Response.json({
        role: registered.claimToken,
        holder: otherHolder ?? roleHolder,
        last_seen: 1,
      });
    }
    return Response.json({
      session_id: sid === "" ? roleHolder : sid,
      machine_id: "controller-start-machine",
      dir: workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, roleHolder),
    });
  });
  cleanup.push(async () => {
    hooks.startupHold?.release();
    hooks.ready?.release();
    for (const turn of turns) turn.reply("Case over.");
  });
  await writeStandinProfile(home, base, hooks.config);
  if (hooks.keybindings !== undefined) {
    await writeFile(path.join(home, ".omp", "agent", "keybindings.yml"), hooks.keybindings);
  }
  return { binary, nats, root, home, workspace, sessions, state, base, turns };
}

async function startController(
  fixture: ControllerFixture,
  hooks: StandinHooks = {},
  args: readonly string[] = CONTROLLER_ARGS,
  launch: { readonly roleClaimRetryFirstDelayMs?: number } = {}
): Promise<ControllerSession> {
  const { cleanup } = fixture;
  const { binary, nats, root, home, workspace, sessions, state, base, turns } =
    await serveController(fixture, "state.json", hooks);
  const secretFile = path.join(root, "controller-secret");
  await writeFile(secretFile, `${fixtureSecret("ctl")}\n`, { mode: 0o600 });
  const startupHold = path.join(root, "startup-hold.ts");
  if (hooks.startupHold !== undefined) await writeFile(startupHold, STARTUP_HOLD_EXTENSION);
  const inputReady = path.join(root, "input-ready.ts");
  if (hooks.waitForInputReady) {
    if (args.at(-1) !== START_COMMAND)
      throw new Error("input marker requires a terminal start command");
    await writeFile(inputReady, INPUT_READY_EXTENSION);
  }

  const terminal = spawnInteractive(
    binary,
    {
      extensions: [
        ...CONTROLLER_EXTENSIONS,
        ...(hooks.startupHold === undefined ? [] : [startupHold]),
        ...(hooks.waitForInputReady ? [inputReady] : []),
      ],
      home,
      workspace,
      sessions,
      env: {
        LEGION_CONTROLLER: "1",
        LEGION_ROLE: "controller",
        LEGION_DAEMON_URL: base,
        LEGION_PROJECT: PROJECT,
        LEGION_STATE_DIR: state,
        LEGION_CONTROLLER_SECRET_FILE: secretFile,
        ENVOY_URL: base,
        ENVOY_NATS_URL: nats,
        LEGION_TEST_STARTUP_HOLD_URL: `${base}${STARTUP_HOLD_ROUTE}`,
        ...(launch.roleClaimRetryFirstDelayMs === undefined
          ? {}
          : {
              LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS: String(launch.roleClaimRetryFirstDelayMs),
            }),
      },
      args: hooks.waitForInputReady
        ? [...args.slice(0, -1), INPUT_READY_COMMAND, START_COMMAND]
        : args,
      cols: COLUMNS,
    },
    cleanup
  );
  let exitCode: number | undefined;
  void terminal.exited.then((code) => {
    exitCode = code;
  });

  const waitFor = async <T>(
    what: string,
    probe: () => T | undefined | Promise<T | undefined>
  ): Promise<T> => {
    const answered = await until(what, async () => {
      if (exitCode !== undefined) {
        throw new Error(`omp exited (${exitCode}) while waiting for ${what}`);
      }
      const fault = hooks.fault?.();
      if (fault !== undefined) throw fault;
      const value = await probe();
      return value === undefined ? undefined : { value };
    }).catch((error: unknown) => {
      throw new Error(`${(error as Error).message}; the screen:\n${terminal.screen()}`, {
        cause: error,
      });
    });
    return answered.value;
  };
  if (hooks.waitForInputReady) {
    await waitFor(
      "the post-initialization input marker",
      () => terminal.screen().includes(INPUT_READY_NOTICE) || undefined
    );
  }

  const writer = (): Writer => (exitCode === undefined ? "alive" : "gone");

  const transcriptWhole = async (): Promise<void> => {
    await waitFor("the transcript to end on a finished line", async () =>
      endsWhole(await transcriptText(sessions)) ? true : undefined
    );
  };

  let taken = 0;
  return {
    terminal,
    turns,
    async nextTurn(what) {
      const turn = await waitFor(what, () => turns[taken]);
      taken += 1;
      return turn;
    },
    transcriptLines: () => transcriptLines(sessions, writer()),
    transcriptWhole,
    messages: () => transcriptMessages(sessions, writer()),
    until: waitFor,
    async shows(what, ...texts) {
      await waitFor(what, () => {
        const screen = terminal.screen();
        return texts.every((text) => screen.includes(text)) ? true : undefined;
      });
    },
  };
}

const RpcStateSchema = z.looseObject({ isStreaming: z.boolean(), isSettled: z.boolean() });

interface DaemonController {
  readonly turns: readonly Turn[];
  nextTurn(what: string): Promise<Turn>;
  deliver(message: string): void;
  state(): Promise<z.infer<typeof RpcStateSchema>>;
  abort(): Promise<void>;
  compact(): Promise<unknown>;
  restart(args?: readonly string[]): Promise<void>;
  transcriptLines(): Promise<string[]>;
  until<T>(what: string, probe: () => T | undefined | Promise<T | undefined>): Promise<T>;
}

async function startDaemonController(
  fixture: ControllerFixture,
  hooks: StandinHooks,
  launch: {
    readonly slackChannels?: readonly string[];
    readonly heartbeatMs?: number;
    readonly stuckToolDeadlineMs?: number;
    readonly extensions?: readonly string[];
    readonly environment?: (base: string) => Promise<Readonly<Record<string, string>>>;
  } = {}
): Promise<DaemonController> {
  const { cleanup } = fixture;
  const { binary, nats, root, home, workspace, sessions, state, base, turns } =
    await serveController(fixture, "state-controller-claim.json", hooks);
  const bootFile = path.join(root, "LEGION_BOOT_TOKEN");
  await writeFile(bootFile, `${fixtureSecret("boot")}\n`, { mode: 0o600 });
  const extensions = [...CONTROLLER_EXTENSIONS, ...(launch.extensions ?? [])];
  if (launch.stuckToolDeadlineMs !== undefined) {
    const tool = path.join(root, "stuck-controller-tool.ts");
    await writeFile(
      tool,
      `export default function (pi) {
        pi.registerTool({
          name: "stuck_controller_tool", label: "Stuck tool", description: "Waits forever",
          parameters: { type: "object", properties: {} },
          execute: () => new Promise(() => {}),
        });
      }`
    );
    extensions.push(tool);
  }

  const environment = (await launch.environment?.(base)) ?? {};
  const responses = new Map<string, PromiseWithResolvers<Record<string, unknown>>>();
  const spawn = (
    args: readonly string[]
  ): { readonly rpc: Rpc; readonly closed: { error?: unknown } } => {
    const closed: { error?: unknown } = {};
    const rpc = spawnRpc(
      binary,
      {
        extensions,
        home,
        workspace,
        sessions,
        env: {
          LEGION_CONTROLLER: "1",
          LEGION_ROLE_PROFILE: "rebuilt",
          LEGION_ROLE: "controller",
          LEGION_BOOT_TOKEN_FILE: bootFile,
          LEGION_SLACK_CHANNELS: (launch.slackChannels ?? []).join(","),
          ...(launch.heartbeatMs === undefined
            ? {}
            : { ENVOY_HEARTBEAT_MS: String(launch.heartbeatMs) }),
          ...(launch.stuckToolDeadlineMs === undefined
            ? {}
            : { LEGION_STALL_CALL_BOUND_MS: String(launch.stuckToolDeadlineMs) }),
          LEGION_DAEMON_URL: base,
          LEGION_PROJECT: PROJECT,
          LEGION_STATE_DIR: state,
          ENVOY_URL: base,
          ENVOY_NATS_URL: nats,
          ...environment,
        },
        args,
        onFrame: (frame) => {
          if ("type" in frame && frame.type === "response" && "id" in frame) {
            responses.get(String(frame.id))?.resolve(frame as Record<string, unknown>);
          }
        },
      },
      cleanup
    );
    rpc.closed.catch((error: unknown) => {
      closed.error = error;
    });
    return { rpc, closed };
  };
  let life = spawn([]);

  const waitFor = async <T>(
    what: string,
    probe: () => T | undefined | Promise<T | undefined>
  ): Promise<T> => {
    const answered = await until(what, async () => {
      if (life.closed.error !== undefined) throw life.closed.error;
      const fault = hooks.fault?.();
      if (fault !== undefined) throw fault;
      const value = await probe();
      return value === undefined ? undefined : { value };
    });
    return answered.value;
  };

  const command = async (body: Record<string, unknown>): Promise<Record<string, unknown>> => {
    const id = randomUUID();
    const waiting = Promise.withResolvers<Record<string, unknown>>();
    responses.set(id, waiting);
    life.rpc.send({ ...body, id });
    const response = await Promise.race([waiting.promise, life.rpc.closed]);
    if (response.success !== true) {
      throw new Error(`omp refused ${String(body.type)}: ${JSON.stringify(response)}`);
    }
    return response;
  };

  let taken = 0;
  return {
    turns,
    async nextTurn(what) {
      const turn = await waitFor(what, () => turns[taken]);
      taken += 1;
      return turn;
    },
    deliver(message) {
      life.rpc.send({ type: "prompt", id: randomUUID(), message });
    },
    async state() {
      return RpcStateSchema.parse((await command({ type: "get_state" })).data);
    },
    async abort() {
      await command({ type: "abort" });
    },
    async compact() {
      return (await command({ type: "compact" })).data;
    },
    async restart(args = []) {
      const { rpc } = life;
      process.kill(rpc.pid, "SIGKILL");
      await rpc.exited;
      life = spawn(args);
    },
    transcriptLines: () =>
      transcriptLines(sessions, life.closed.error === undefined ? "alive" : "gone"),
    until: waitFor,
  };
}

function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

const ToolListSchema = z.looseObject({ tools: z.array(z.looseObject({ name: z.string() })) });

async function submit(session: ControllerSession, text: string): Promise<void> {
  session.terminal.write(text);
  await session.shows("the input in the composer", text);
  session.terminal.write("\r");
}

async function waitIdle(session: DaemonController): Promise<void> {
  await session.until("the controller to settle", async () =>
    (await session.state()).isSettled ? true : undefined
  );
}

async function isSettledOn(session: ControllerSession, reply: string): Promise<boolean> {
  const screen = session.terminal.screen();
  if (!screen.includes(reply) || screen.includes(BUSY)) return false;
  const last = (await session.messages()).at(-1)?.message;
  return last?.role === "assistant" && last.stopReason === "stop";
}

async function settledOn(session: ControllerSession, reply: string): Promise<void> {
  await session.until("the session to settle on the reply", async () =>
    (await isSettledOn(session, reply)) ? true : undefined
  );
}

interface StoredMessage {
  readonly summary: string;
  deliver(sid: string, delivered?: number): Promise<unknown>;
}

interface ControllerInbound {
  storeCard(sid: string, label: string): StoredMessage;
  storeMention(channel: string): StoredMessage;
}

async function controllerInbound(
  fixture: ControllerFixture,
  nats: string
): Promise<ControllerInbound> {
  const { cleanup } = fixture;
  const connection = await connect({ servers: nats });
  cleanup.push(() => connection.close());
  await deleteRelayCapturingStreams(connection);
  const codec = StringCodec();
  let sequence = 0;
  const store = (
    subject: string,
    summary: string,
    envelope: Record<string, unknown>
  ): StoredMessage => {
    const seq = ++sequence;
    const storedAt = new Date().toISOString();
    const frame = codec.encode(
      JSON.stringify({ ...envelope, topic: subject, payload_summary: summary })
    );
    return {
      summary,
      deliver: (sid, delivered = 1) =>
        sendRelayFrame({
          connection,
          newHeaders: natsHeaders,
          sessionID: sid,
          subject,
          payload: frame,
          seq,
          storedAt,
          delivered,
        }),
    };
  };
  const storeMention = (channel: string): StoredMessage => {
    const id = randomUUID();
    const words = `@controller MENTION-${id.slice(0, 8)}`;
    const timestamp = (Date.now() / 1_000).toFixed(6);
    return store(`notifications.slack.${SLACK_TEAM}.${channel}.mention`, words, {
      event_id: id,
      source: "slack",
      source_event_id: id,
      dedupe_key: `slack:${id}`,
      issued_at: Date.now(),
      payload: JSON.stringify({
        kind: "mention",
        event_type: "app_mention",
        subtype: "",
        team_id: SLACK_TEAM,
        channel_id: channel,
        channel_type: "channel",
        user_id: "U0CONTROLLERTEST",
        bot_id: "",
        bot_name: "",
        ts: timestamp,
        event_ts: timestamp,
        thread_ts: "",
        text: words,
      }),
      trace_id: randomUUID(),
    });
  };
  return {
    storeCard(sid, label) {
      const key = `${label}-${randomUUID()}`;
      return store(`notifications.agent.${sid}`, `CARD-${key}`, {
        event_id: `evt-${key}`,
        source: "agent",
        source_session: "ses-peer-agent",
        source_event_id: `source-${key}`,
        dedupe_key: `agent.${sid}.${key}`,
        issued_at: Date.now(),
        trace_id: `trace-${key}`,
      });
    },
    storeMention,
  };
}

export type { ControllerFixture, ControllerSession, DaemonController, StandinHooks };
export {
  BUSY,
  BUSY_FIRST_DELAY_MS,
  COLD_PANE_GUARD_MS,
  CONTROLLER_ARGS,
  conversation,
  createControllerFixture,
  isSettledOn,
  MessageEntrySchema,
  newHold,
  PROJECT,
  SLACK_CHANNEL,
  START_COMMAND,
  settledOn,
  startDaemonController,
  submit,
  ToolListSchema,
  WAKE_ONE,
  waitIdle,
};
