import { expect } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
import { mkdir, readFile, writeFile } from "node:fs/promises";
=======
import { existsSync } from "node:fs";
import { mkdir, mkdtemp, readFile, symlink, writeFile } from "node:fs/promises";
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
import * as path from "node:path";
import {
  type Envelope,
  EnvelopeSchema,
  LISTENER_CALL_ATTEMPTS,
  LISTENER_CALL_TIMEOUT_MS,
  TASK_CLAIM_PATH,
  TASK_SEND_PATH,
} from "@legion/contracts";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import {
  type Block,
  type Cleanup,
  deleteRelayCapturingStreams,
  deliveryFor,
  messageStream,
  natsConnection,
  type OmpNatsGuard,
  ompNatsGuard,
  ompRoot,
  type Request,
  type Rpc,
  resumeId,
  sendRelayFrame,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { endsWhole, writtenLines } from "@legion/test-fixtures/transcript-lines";
import { settled, timeLeft, until as waitUntil } from "@legion/test-fixtures/wait";
import { createInbox, errors, headers, type NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { z } from "zod";
import { LISTENER_LONGEST_WAIT_MS } from "../src/ended-subagent-mail";
import { readCardLines } from "./card-entries";

export function createCardDeliveryFixture() {
  const { skip, setup } = ompNatsGuard();
  const cleanup: Cleanup = [];
  return {
    skip,
    cleanup,
    startSession: startSession.bind(undefined, setup, cleanup),
    async cleanupRow() {
      const failures: unknown[] = [];
      for (const step of cleanup.splice(0).reverse()) {
        try {
          await step();
        } catch (error) {
          failures.push(error);
        }
      }
      if (failures.length === 1) throw failures[0];
      if (failures.length > 1) {
        throw new AggregateError(failures, `${failures.length} cleanup steps failed`, {
          cause: failures[0],
        });
      }
    },
  };
}

const DISPATCH_TOKEN = fixtureSecret("dsp");

const RELAY_STREAM = "card-delivery-stream";

interface HeldAnswer<T> {
  readonly promise: Promise<T>;
  resolve(value: T): void;
  reject(reason?: unknown): void;
}

export function text(reply: string): Block {
  return { type: "text", text: reply };
}

export const HELD_COMMAND = "/held";
export const SILENT_COMMAND = "/silent";

export interface PersonMessage {
  readonly id: string;
  readonly body: string;
}

export function personMessage(kind: string, label: string): PersonMessage {
  return { id: randomUUID(), body: `${kind}-${label}-${randomUUID().slice(0, 8)}` };
}

function forwardedRoleEnvelope(summary: string, label: string): string {
  const minted = createHash("sha256").update(label).digest("hex").slice(0, 32);
  return JSON.stringify({
    event_id: `evt-${label}`,
    source: "envoy",
    source_event_id: `source-${label}`,
    topic: "notifications.role.card-delivery",
    dedupe_key: `envoy.role.forward.publish.${minted}`,
    issued_at: Date.now(),
    payload_summary: summary,
    trace_id: `trace-${label}`,
  });
}

function dispatchMessageEnvelope(
  sid: string,
  messageID: string,
  body: string,
  label: string,
  mode: "aside" | "btw" | "steer",
  place: { readonly issueKey?: string; readonly target?: string } = {}
): string {
  const actor = { id: "alice", kind: "user" };
  const issueKey = place.issueKey ?? null;
  const kind = issueKey === null ? "send" : "message";
  return JSON.stringify({
    controller_delivery: "deliberate",
    dedupe_key: `${kind}-${label}`,
    event_id: `dispatch-${kind}-${label}`,
    issued_at: Date.now(),
    payload: JSON.stringify({
      event: {
        actor,
        issue_key: issueKey,
        payload: {
          author: actor,
          body,
          created_at: "2026-10-26T00:00:00Z",
          deliveries: [],
          id: messageID,
          in_reply_to: null,
          issue_key: issueKey,
          target: place.target ?? `session:${sid}`,
        },
        type: "message.created",
      },
      delivery: { attempt: 1, mode },
    }),
    payload_summary: body,
    source: "dispatch",
    source_event_id: "1",
    topic: `notifications.agent.${sid}`,
    trace_id: `${kind}-${label}`,
  });
}

function directPostEnvelope(
  sid: string,
  postID: string,
  body: string,
  label: string,
  mode: "aside" | "steer"
): string {
  const actor = { id: "alice", kind: "user" };
  const target = `session:${sid}`;
  const createdAt = "2026-10-26T00:00:00Z";
  return JSON.stringify({
    controller_delivery: "deliberate",
    dedupe_key: `post-${label}`,
    event_id: `dispatch-post-${label}`,
    issued_at: Date.now(),
    payload: JSON.stringify({
      event: {
        id: 0,
        seq: 0,
        type: "comment.created",
        issue_key: null,
        artifact_id: null,
        project: "",
        actor,
        notify: false,
        created_at: createdAt,
        payload: {
          id: postID,
          issue_key: null,
          artifact_id: null,
          artifact_name: "",
          direct_session_id: sid,
          broadcast_id: null,
          author: actor,
          body,
          reply_to: null,
          answers: null,
          ask_id: null,
          created_at: createdAt,
          edited_at: null,
          deleted_at: null,
          deleted_by: null,
          mentions: [{ target, delivery: mode, session_id: sid }],
          deliveries: [],
          reply_block: null,
        },
      },
      delivery: { attempt: 1, mode, comment_id: postID, target },
    }),
    payload_summary: body,
    source: "dispatch",
    source_event_id: "1",
    topic: `notifications.agent.${sid}`,
    trace_id: `post-${label}`,
  });
}

export interface Turn {
  readonly request: Request;
  readonly index: number;
  reply(blocks: readonly Block[], inputTokens?: number): void;
}

const RpcStateSchema = z.object({
  isSettled: z.boolean(),
  sessionFile: z.string().optional(),
  queuedMessages: z.object({ steering: z.array(z.string()) }),
});

type Plugin = "envoy" | "untyped";

const PLUGIN_ENTRY =
  process.env.LEGION_TEST_PI_ENVOY_ENTRY ?? path.join(import.meta.dir, "../extensions/envoy.ts");

export function silentRanFile(root: string): string {
  return path.join(root, "silent-ran");
}

export function heldFiles(root: string): {
  readonly started: string;
  readonly ran: string;
  readonly hold: string;
} {
  return {
    started: path.join(root, "held-started"),
    ran: path.join(root, "held-ran"),
    hold: path.join(root, "held-hold"),
  };
}

function silentCommandExtension(ranFile: string): string {
  return `import { appendFileSync } from "node:fs";

export default function silentCommand(pi) {
  pi.registerCommand(${JSON.stringify(SILENT_COMMAND.slice(1))}, {
    description: "Run, and print nothing",
    handler: async () => {
      appendFileSync(${JSON.stringify(ranFile)}, "ran\\n");
    },
  });
}
`;
}

function heldCommandExtension(startedFile: string, ranFile: string, holdFile: string): string {
  return `import { appendFileSync, existsSync } from "node:fs";

export default function heldCommand(pi) {
  pi.registerCommand(${JSON.stringify(HELD_COMMAND.slice(1))}, {
    description: "Run until released, and print nothing",
    handler: async () => {
      appendFileSync(${JSON.stringify(startedFile)}, "started\\n");
      while (existsSync(${JSON.stringify(holdFile)})) {
        const { promise, resolve } = Promise.withResolvers();
        setTimeout(resolve, 50);
        await promise;
      }
      appendFileSync(${JSON.stringify(ranFile)}, "ran\\n");
    },
  });
}
`;
}

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
function relativeSpecifier(file: string, target: string): string {
  const relative = path.relative(path.dirname(file), target);
  return JSON.stringify(relative.startsWith("../") ? relative : `./${relative}`);
}

function untypedHostExtension(entry: string, file: string): string {
  return `import plugin from ${relativeSpecifier(file, entry)};
=======
function refuseRoutineInput(body: string | undefined): string {
  if (body === undefined) return "";
  return `
      if (key === "sendMessage") return (message, options) => {
        if (JSON.stringify(message).includes(${JSON.stringify(body)})) {
          throw new Error("the fixture refuses this routine copy");
        }
        return target.sendMessage(message, options);
      };`;
}

function untypedHostExtension(entry: string, file: string, refuseRoutine?: string): string {
  const relative = path.relative(path.dirname(file), entry);
  const specifier = relative.startsWith("../") ? relative : `./${relative}`;
  return `import plugin from ${JSON.stringify(specifier)};
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31

export default function untypedHost(pi) {
  const host = new Proxy(pi, {
    get(target, key) {
      if (key === "sendUserInput") return undefined;
      ${refuseRoutineInput(refuseRoutine)}
      const value = Reflect.get(target, key, target);
      return typeof value === "function" ? value.bind(target) : value;
    },
    has(target, key) {
      return key !== "sendUserInput" && Reflect.has(target, key);
    },
  });
  return plugin(host);
}
`;
}

export function subagentNoticeFile(root: string, state: "idle" | "working", session: string) {
  return path.join(root, `notice-${state}-${encodeURIComponent(session)}`);
}

function subagentNoticeExtension(root: string, file: string): string {
  const inbox = path.join(import.meta.dir, "../src/subagent-inbox.ts");
  return `
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { showSubagentNotice } from ${relativeSpecifier(file, inbox)};
export default function (pi) {
  const shown = new Map();
  pi.on("session_start", (_event, ctx) => {
    const session = encodeURIComponent(ctx.sessionManager.getSessionId());
    ctx.setInterval(() => {
      const state = ctx.isIdle() ? "idle" : "working";
      const asked = ${JSON.stringify(path.join(root, "notice-"))} + state + "-" + session;
      if (shown.has(asked) || !existsSync(asked)) return;
      shown.set(asked, readFileSync(asked, "utf8"));
      showSubagentNotice(pi, ctx, shown.get(asked));
      writeFileSync(asked + "-sent", "");
    }, 50);
  });
  pi.on("message_end", (event) => {
    if (event.message.role !== "custom") return;
    for (const [asked, notice] of shown) {
      if (event.message.content === notice) writeFileSync(asked + "-written", "");
    }
  });
}
`;
}

export type JournalEntry = Readonly<Record<string, unknown>>;

export interface CardSession {
  readonly root: string;
  readonly sid: string;
  readonly turns: readonly Turn[];
  readonly frames: readonly object[];
  readonly requests: readonly Request[];
  readonly taskClaimReplies: readonly unknown[];
  readonly taskSendStatuses: readonly number[];
  releaseNativeWake(): void;
  nextTurn(what: string, which?: (turn: Turn) => boolean): Promise<Turn>;
  card(label: string): Promise<string>;
  topicCard(topic: string, label: string): Promise<void>;
  readonly agentSends: readonly Envelope[];
  agentFrame(envelope: Envelope): Promise<void>;
  expectNoNativeRelay(id: string): Promise<void>;
  send(
    label: string,
    message?: PersonMessage,
    options?: {
      readonly isGivenAgain?: boolean;
      readonly mode?: "aside" | "steer";
      readonly storedAt?: string;
    }
  ): Promise<string>;
  post(label: string, message?: PersonMessage): Promise<string>;
  issueMessage(
    label: string,
    message: PersonMessage,
    options?: {
      readonly storedAt?: string;
      readonly issueKey?: string;
      readonly target?: string;
    }
  ): Promise<void>;
  btw(label: string, message: PersonMessage): Promise<void>;
  reply(messageID: string, what: string): Promise<Record<string, unknown>>;
  replied(messageID: string): boolean;
  lateBtw(label: string): Promise<string>;
  command(command: Record<string, unknown>): Promise<Record<string, unknown>>;
  state(): Promise<z.infer<typeof RpcStateSchema>>;
  settled(): Promise<void>;
  cardEntries(): Promise<string[]>;
  journal(): Promise<JournalEntry[]>;
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
  restart(signal?: NodeJS.Signals): Promise<void>;
=======
  restart(mode?: {
    readonly entry?: string;
    readonly untyped?: true;
    readonly sessionID?: string;
    readonly allowRoutine?: true;
  }): Promise<void>;
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
  until<T>(what: string, probe: () => T | undefined | Promise<T | undefined>): Promise<T>;
  releaseStartup(): void;
  startupEnded(): string | undefined;
  setupHeld(): Promise<void>;
  releaseSetup(): void;
  heartbeats(count: number): Promise<void>;
}

async function until<T>(
  what: string,
  probe: () => T | undefined | Promise<T | undefined>,
  closed: { readonly error?: unknown }
): Promise<T> {
  const { value } = await waitUntil(what, async () => {
    if (closed.error !== undefined) throw closed.error;
    const read = await probe();
    return read === undefined ? undefined : { value: read };
  });
  return value;
}

async function startSession(
  setup: OmpNatsGuard["setup"],
  cleanup: Cleanup,
  options: {
    readonly config?: readonly string[];
    readonly holdStartup?: boolean;
    readonly holdSetup?: boolean;
    readonly plugin?: Plugin;
    readonly silentCommand?: boolean;
    readonly heldCommand?: boolean;
    readonly answerNonToolCalls?: boolean;
    readonly subagentDirect?: boolean;
    readonly watchAgentParking?: boolean;
    readonly probeTaskThreads?: boolean;
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
    readonly showsSubagentNotices?: boolean;
    readonly heartbeatMs?: number;
    readonly skill?: { readonly name: string; readonly words: string };
    readonly env?: Readonly<Record<string, string>>;
    readonly extensions?: readonly string[];
=======
    readonly listener?: string;
    readonly refuseRoutine?: string;
    readonly holdNativeWake?: boolean;
    readonly sessionID?: string;
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
  } = {}
): Promise<CardSession> {
  const {
    config = [],
    holdStartup = false,
    holdSetup = false,
    silentCommand = false,
    heldCommand = false,
  } = options;
  let plugin = options.plugin ?? "envoy";
  let entry = PLUGIN_ENTRY;
  const { binary, nats } = setup();
  const { root, home, workspace, sessions } = await ompRoot(binary, "card-delivery-omp-", cleanup);

  const startupHold = holdStartup ? Promise.withResolvers<void>() : undefined;
  let startupEnd: string | undefined;
  const endStartup = (how: string): void => {
    if (startupHold !== undefined) startupEnd ??= how;
  };
  const releaseStartup = (): void => {
    endStartup("the row released it");
    startupHold?.resolve();
  };
  let abandonedAttempts = 0;
  let setupHold = holdSetup ? Promise.withResolvers<void>() : undefined;
  const releaseSetup = setupHold?.resolve ?? (() => undefined);
  const nativeWakeHold = options.holdNativeWake ? Promise.withResolvers<void>() : undefined;
  const releaseNativeWake = () => nativeWakeHold?.resolve();
  const turns: Turn[] = [];
  const sends = new Map<string, { readonly body: string; readonly mode: "aside" | "steer" }>();
  const agentSends: Envelope[] = [];
  const taskClaimReplies: unknown[] = [];
  const taskSendStatuses: number[] = [];
  const proxyObservations: string[] = [];
  const registrationsByTopic = new Map<string, Set<string>>();
  const answerStandin: Parameters<typeof serveStandin>[1] = async (url, body, request) => {
    if (url.pathname === "/anthropic/v1/messages") {
      if (options.answerNonToolCalls && (!Array.isArray(body.tools) || body.tools.length === 0)) {
        return new Response(messageStream([text("Watcher")], "msg_auxiliary"), {
          headers: { "content-type": "text/event-stream" },
        });
      }
      endStartup(
        "a model turn reached the stand-in while it still held the startup's registration: a " +
          "turn started inside the host's startup, or the host ended its startup at its " +
          "session_start cap (EXTENSION_HANDLER_TIMEOUT_MS, 30 s, Oh My Pi runner.ts:154)"
      );
      const index = turns.length;
      const answer = Promise.withResolvers<string>();
      turns.push({
        request: { path: url.pathname, body },
        index,
        reply: (blocks, inputTokens) =>
          answer.resolve(messageStream(blocks, `msg_${index}`, inputTokens)),
      });
      return new Response(await answer.promise, {
        headers: { "content-type": "text/event-stream" },
      });
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === "/fixture/native-wake") {
      await nativeWakeHold?.promise;
      return new Response();
    }
    if (url.pathname === "/fixture/native-wake-result") return new Response();
    if (options.listener !== undefined && url.pathname.startsWith("/v1/")) {
      const state = typeof body.source_session === "string" ? body.source_session : body.session_id;
      const proxied = await fetch(new URL(url.pathname + url.search, options.listener), {
        method: request.method,
        headers: {
          "content-type": "application/json",
          ...(typeof state === "string" ? { "x-fixture-session": state } : {}),
        },
        ...(request.method === "GET" || request.method === "DELETE" ? {} : { body: JSON.stringify(body) }),
        signal: request.signal,
      });
      proxyObservations.push(`${request.method} ${url.pathname} returned ${proxied.status}`);
      if (url.pathname === TASK_SEND_PATH) taskSendStatuses.push(proxied.status);
      if (url.pathname === TASK_CLAIM_PATH && proxied.ok) {
        taskClaimReplies.push(await proxied.clone().json());
      }
      return new Response(proxied.body, { status: proxied.status, headers: proxied.headers });
    }
    if (url.pathname === "/api/v1/asks/open") {
      if (setupHold !== undefined) {
        const held = setupHold.promise;
        setupHold = undefined;
        await held;
      }
      return new Response("unavailable", { status: 503 });
    }
    const accept = url.pathname.match(/^\/api\/v1\/messages\/([^/]+)\/deliveries\/(\d+)\/accept$/);
    if (accept !== null) {
      const messageID = accept[1] as string;
      const stored = sends.get(messageID);
      return Response.json({
        message_id: messageID,
        body: stored?.body ?? "",
        delivery: stored?.mode ?? "steer",
        accepted_as: "user_turn",
        attempt: Number(accept[2]),
      });
    }
    const take = url.pathname.match(/^\/api\/v2\/comments\/([^/]+)\/deliveries\/(\d+)\/state$/);
    if (take !== null && request.method === "PUT") {
      const postID = take[1] as string;
      const stored = sends.get(postID);
      return Response.json({
        comment_id: postID,
        body: stored?.body ?? "",
        delivery: stored?.mode ?? "steer",
        accepted_as: "user_turn",
        attempt: Number(take[2]),
      });
    }
    const read = url.pathname.match(/^\/api\/v1\/messages\/([^/]+)$/);
    if (read !== null && request.method === "GET") {
      const messageID = read[1] as string;
      return Response.json({
        message: {
          id: messageID,
          body: sends.get(messageID)?.body ?? "",
          deliveries: [{ attempt: 1, session_id: sid, state: "sent", reply_id: null }],
        },
        replies: [],
      });
    }
    if (/^\/api\/v1\/messages\/[^/]+\/reply$/.test(url.pathname)) {
      return Response.json({}, { status: 201 });
    }
    if (url.pathname === "/v1/messages/send") {
      const recipient = z.string().min(1).parse(body.target_session);
      const eventID = randomUUID();
      const envelope = EnvelopeSchema.parse({
        event_id: eventID,
        source: "agent",
        source_event_id: eventID,
        source_session: body.source_session,
        topic: `notifications.agent.${recipient}`,
        dedupe_key: `agent.${recipient}.${eventID}`,
        issued_at: Date.now(),
        payload_summary: body.message,
        payload: body.message,
        trace_id: eventID,
        in_reply_to: body.in_reply_to,
        expects_reply: body.expects_reply,
      });
      agentSends.push(envelope);
      return Response.json({ ...envelope, recipient });
    }
    const id = typeof body.session_id === "string" ? body.session_id : "";
    const interest = { session_id: id, machine_id: "card-delivery-machine", dir: workspace };
    if (url.pathname === "/v1/interests/subscribe") {
      if (startupHold !== undefined && startupEnd === undefined) {
        request.signal.addEventListener("abort", () => {
          abandonedAttempts += 1;
          if (abandonedAttempts >= LISTENER_CALL_ATTEMPTS) {
            endStartup(
              `the client gave up its registration call, all ${LISTENER_CALL_ATTEMPTS} of its ` +
                `attempts of ${LISTENER_CALL_TIMEOUT_MS} ms (LISTENER_CALL_ATTEMPTS and ` +
                "LISTENER_CALL_TIMEOUT_MS, contracts/src/envoy-session.ts), so session_start " +
                "returned"
            );
          }
        });
        await startupHold.promise;
      }
      const topics = z.array(z.string()).parse(body.topics ?? []);
      registrationsByTopic.set(id, new Set(topics));
      return Response.json({
        ...interest,
        topics,
        ...(options.subagentDirect ? { subagent_direct: true } : {}),
        ...deliveryFor(url.pathname, body, id),
      });
    }
    if (url.pathname === "/v1/interests/unsubscribe") {
      const registeredTopics = registrationsByTopic.get(id);
      for (const topic of z.array(z.string()).parse(body.topics ?? []))
        registeredTopics?.delete(topic);
      return Response.json({ ...interest, topics: [...(registeredTopics ?? [])] });
    }
    return Response.json({ ...interest, topics: [] });
  };
  const { requests, base } = serveStandin(
    cleanup,
    answerStandin,
    options.probeTaskThreads || options.listener !== undefined ? { idleTimeout: 0 } : undefined
  );
  cleanup.push(async () => {
    releaseStartup();
    releaseSetup();
    releaseNativeWake();
    for (const turn of turns) turn.reply([text("Case over.")]);
  });
  await writeStandinProfile(home, base, config);
  if (options.skill !== undefined) {
    const { name, words } = options.skill;
    const skill = path.join(home, ".omp", "agent", "skills", name);
    await mkdir(skill, { recursive: true });
    await writeFile(
      path.join(skill, "SKILL.md"),
      `---\nname: ${name}\ndescription: The skill of a case\n---\n\n${words}\n`
    );
  }

  const buildEnvoyFacade = async (source: string): Promise<string> => {
    const staged = await mkdtemp(path.join(root, "envoy-facade-"));
    const outdir = path.join(staged, "packages/pi-envoy/extensions");
    await mkdir(outdir, { recursive: true });
    const adjacentSkills = path.join(path.dirname(entry), "skills");
    if (existsSync(adjacentSkills)) {
      await symlink(adjacentSkills, path.join(outdir, "skills"), "dir");
    } else {
      await symlink(path.resolve(path.dirname(entry), "../../../skills"), path.join(staged, "skills"), "dir");
    }
    const result = await Bun.build({
      entrypoints: [source],
      target: "bun",
      outdir,
      external: ["@oh-my-pi/pi-ai", "@oh-my-pi/pi-coding-agent", "@oh-my-pi/pi-tui", "@oh-my-pi/pi-utils"],
    });
    const output = result.outputs[0];
    if (!result.success || result.outputs.length !== 1 || output === undefined) {
      throw new Error(`could not build Pi Envoy fixture extension: ${result.logs.join("\n")}`);
    }
    return output.path;
  };

  let refusedRoutine = options.refuseRoutine;

  const extensionsFor = async (): Promise<string[]> => {
    const loaded: string[] = [];
    if (plugin === "envoy") {
      if (refusedRoutine === undefined && !options.holdNativeWake) {
        loaded.push(entry);
      } else {
        const facade = path.join(root, "card-delivery-envoy.ts");
        await writeFile(facade, `import plugin from ${JSON.stringify(entry)};
export default function cardDeliveryEnvoy(pi) {
  const report = (endpoint, body) => fetch(${JSON.stringify(base)} + endpoint, {
    method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(body),
  });
  ${options.holdNativeWake ? `
  // The plugin hands the host a task's text tagged with the task's id: the input hook holds it.
  const wake = /^agent-task-[a-f0-9]{64}$/;
  let sending;
  pi.on("input", async (event, context) => {
    if (event.source !== "extension" || sending === undefined || !event.text.startsWith("Task from Envoy session ")) return;
    await report("/fixture/native-wake", { task: sending, session: context.sessionManager.getSessionId() });
  });
  if (typeof pi.sendUserInput !== "function") throw new Error("fixture has no native host input method");
  ` : ""}
  return plugin(new Proxy(pi, {
    get(target, key) {
      ${options.holdNativeWake ? `
      if (key === "sendUserInput") return async (input, options) => {
        const task = typeof options?.tag === "string" && wake.test(options.tag) ? options.tag : undefined;
        if (task !== undefined) sending = task;
        let handled = "threw";
        try {
          const result = await target.sendUserInput(input, options);
          handled = result.handled;
          return result;
        } finally {
          if (task !== undefined) await report("/fixture/native-wake-result", { task, handled });
        }
      };
      ` : ""}
      ${refuseRoutineInput(refusedRoutine)}
      const value = Reflect.get(target, key, target);
      return typeof value === "function" ? value.bind(target) : value;
    },
  }));
}
`);
        loaded.push(await buildEnvoyFacade(facade));
      }
    }
    if (plugin === "untyped") {
      const facade = path.join(root, "untyped-host.ts");
      await writeFile(facade, untypedHostExtension(entry, facade, refusedRoutine));
      loaded.push(refusedRoutine === undefined ? facade : await buildEnvoyFacade(facade));
    }
    if (silentCommand) {
      const command = path.join(root, "silent-command.ts");
      await writeFile(command, silentCommandExtension(silentRanFile(root)));
      loaded.push(command);
    }
    if (heldCommand) {
      const command = path.join(root, "held-command.ts");
      const files = heldFiles(root);
      await writeFile(command, heldCommandExtension(files.started, files.ran, files.hold));
      loaded.push(command);
    }
    if (options.watchAgentParking) {
      const watcher = path.join(root, "park-watcher.ts");
      await writeFile(
        watcher,
        `
import { AgentRegistry } from "@oh-my-pi/pi-coding-agent";
export default function (pi) {
  pi.on("session_shutdown", async (_event, ctx) => {
    const file = ctx.sessionManager.getSessionFile();
    if (file === undefined) return;
    const ref = AgentRegistry.global().list().find((agent) => agent.sessionFile === file);
    if (ref?.status !== "parked") return;
    const marker = ${JSON.stringify(path.join(root, "parked-agent"))};
    await Bun.write(
      ${options.probeTaskThreads ? 'marker + "-" + encodeURIComponent(ctx.sessionManager.getSessionId())' : "marker"},
      ref.id
    );
  });
}
`
      );
      loaded.push(watcher);
    }
    if (options.probeTaskThreads) {
      const probe = path.join(root, "task-thread-probe.ts");
      await writeFile(
        probe,
        `
import { isMainThread } from "node:worker_threads";
export default function (pi) {
  pi.registerTool({
    name: "fixture_task_thread",
    label: "Task thread",
    description: "Report the thread and host session executing this tool",
    parameters: pi.zod.object({}),
    execute: async (_id, _params, _signal, _onUpdate, ctx) => ({
      content: [{ type: "text", text: JSON.stringify({
        main: isMainThread,
        sessionId: ctx.sessionManager.getSessionId(),
      }) }],
    }),
  });
}
`
      );
      loaded.push(probe);
    }
    if (options.showsSubagentNotices) {
      const teller = path.join(root, "subagent-notice.ts");
      await writeFile(teller, subagentNoticeExtension(root, teller));
      loaded.push(teller);
    }
    loaded.push(...(options.extensions ?? []));
    return loaded;
  };

  const frames: object[] = [];
  const responses = new Map<string, HeldAnswer<Record<string, unknown>>>();
  const closed: { error?: unknown } = {};
  let live: Rpc | undefined;
  let running = false;
  const start = async (args: readonly string[]): Promise<void> => {
    const extensions = await extensionsFor();
    const life = spawnRpc(
      binary,
      {
        extensions,
        home,
        workspace,
        sessions,
        skills: options.skill !== undefined,
        env: {
          ENVOY_URL: base,
          ENVOY_NATS_URL: nats,
          DISPATCH_URL: base,
          DISPATCH_TOKEN,
          ...(holdStartup ? { ENVOY_PASS_DEADLINE_MS: String(Math.floor(timeLeft())) } : {}),
          ...(options.heartbeatMs === undefined
            ? {}
            : { ENVOY_HEARTBEAT_MS: String(options.heartbeatMs) }),
          ...options.env,
        },
        args,
        onFrame: (frame) => {
          frames.push(frame);
          if ("type" in frame && frame.type === "response" && "id" in frame) {
            const waiting = responses.get(String(frame.id));
            waiting?.resolve(frame as Record<string, unknown>);
          }
        },
      },
      cleanup
    );
    live = life;
    running = true;
    life.closed.catch((error: unknown) => {
      if (live === life) closed.error = error;
    });
    void life.exited.then(() => {
      if (live === life) running = false;
    });
  };

  const registrations = (): string[] =>
    requests.flatMap((request) =>
      request.path === "/v1/interests/subscribe" &&
      typeof request.body.session_id === "string" &&
      request.body.session_id !== ""
        ? [request.body.session_id]
        : []
    );
  const registered = (seen: number): Promise<string> =>
    until("the session's registration with the listener", () => registrations()[seen], closed);
  await start(options.sessionID === undefined ? [] : ["--session-id", options.sessionID]);
  let sid = await registered(0).catch((error: unknown) => {
    if (options.listener === undefined) throw error;
    const notices = frames.flatMap((frame) => {
      if (!("type" in frame) || frame.type !== "extension_ui_request") return [];
      const notice = JSON.stringify(frame);
      return notice.includes("envoy: this session is not registered") ? [notice] : [];
    });
    throw new Error(
      `Pi did not register with the real listener. HTTP: ${proxyObservations.join(", ") || "none"}. ` +
      `Registration warnings: ${notices.join(", ") || "none"}.`,
      { cause: error }
    );
  });

  const connection: NatsConnection = await natsConnection(connect, nats, "the card deliveries");
  cleanup.push(() => connection.close());
  if (options.listener === undefined) await deleteRelayCapturingStreams(connection);
  const encoder = new TextEncoder();
  const stored = (): string => `notifications.agent.${sid}`;

  const listener: Pick<NatsConnection, "request"> = {
    request(subject, payload, options) {
      const reply = createInbox();
      const answers = connection.subscribe(reply);
      const sent = options?.headers ?? headers();
      void (async () => {
        let delivered = 1;
        for await (const answer of answers) {
          if (answer.string() !== "nak") continue;
          await Bun.sleep(Math.min(LISTENER_LONGEST_WAIT_MS, 1_000 * 2 ** (delivered - 1)));
          if (connection.isClosed()) return;
          delivered += 1;
          sent.set(RelayHeader.delivered, String(delivered));
          connection.publish(subject, payload, { headers: sent, reply });
        }
      })();
      const timeout = options?.timeout ?? 1_000;
      return connection.request(subject, payload, { timeout, headers: sent, noMux: true, reply });
    },
  };

  let streamSeq = 0;
  const relayFrame = async (
    what: string,
    envelope: string,
    storedAt?: string,
    subject = stored(),
    over: Pick<NatsConnection, "request"> = connection
  ): Promise<void> => {
    streamSeq += 1;
    const within = Math.floor(timeLeft());
    try {
      await sendRelayFrame({
        connection: over,
        newHeaders: headers,
        sessionID: sid,
        subject,
        payload: encoder.encode(envelope),
        seq: streamSeq,
        ...(storedAt === undefined ? {} : { storedAt }),
        withinMs: within,
        stopped: closed,
      });
    } catch (error) {
      throw new Error(
        `${what} failed (its sends were bounded by the row's deadline, ${within} ms after they ` +
          `began): ${String(error)}`
      );
    }
  };

  const claimed = new Set<number>();
  const session: CardSession = {
    root,
    get sid() {
      return sid;
    },
    turns,
    frames,
    requests,
    taskClaimReplies,
    taskSendStatuses,
    releaseNativeWake,
    async nextTurn(what, which = () => true) {
      const turn = await until(
        what,
        () => turns.find((each) => !claimed.has(each.index) && which(each)),
        closed
      );
      claimed.add(turn.index);
      return turn;
    },
    async card(label) {
      const summary = `CARD-${label}-${randomUUID().slice(0, 8)}`;
      await relayFrame(
        `the session to take card ${label}`,
        forwardedRoleEnvelope(summary, `${label}-${randomUUID()}`)
      );
      return summary;
    },
    async topicCard(topic, label) {
      await relayFrame(
        `the session to take topic card ${label}`,
        JSON.stringify({
          event_id: `evt-${label}`,
          source: "github",
          source_event_id: label,
          topic,
          dedupe_key: `github.${label}`,
          issued_at: Date.now(),
          payload_summary: label,
          trace_id: `trace-${label}`,
        }),
        undefined,
        topic
      );
    },
    agentSends,
    async agentFrame(envelope) {
      const recipient = sid;
      if (!registrationsByTopic.get(recipient)?.has(envelope.topic)) {
        throw new Error(`consumer ${recipient} is not registered for ${envelope.topic}`);
      }
      await relayFrame(
        `the session ${recipient} to take agent message ${envelope.event_id}`,
        JSON.stringify(envelope),
        undefined,
        envelope.topic,
        listener
      );
    },
    async expectNoNativeRelay(id) {
      const refusal = await connection.request(deliverSubject(id), "").then(
        () => undefined,
        (error: unknown) => error
      );
      expect(refusal instanceof errors.RequestError && refusal.isNoResponders()).toBe(true);
    },
    async send(label, message = personMessage("SEND", label), sendOptions = {}) {
      const { isGivenAgain = false, mode = "steer", storedAt } = sendOptions;
      sends.set(message.id, { body: message.body, mode });
      await relayFrame(
        `the session to take Send ${label}`,
        dispatchMessageEnvelope(sid, message.id, message.body, label, mode),
        storedAt,
        stored(),
        isGivenAgain ? listener : connection
      );
      await until(
        `Dispatch's accept of Send ${label}`,
        () =>
          requests.some((request) => request.path.includes(`/messages/${message.id}/deliveries/`))
            ? true
            : undefined,
        closed
      );
      return message.body;
    },
    async post(label, message = personMessage("POST", label)) {
      sends.set(message.id, { body: message.body, mode: "steer" });
      await relayFrame(
        `the session to take post ${label}`,
        directPostEnvelope(sid, message.id, `FRAME-${label}`, label, "steer")
      );
      await until(
        `Dispatch's take of post ${label}`,
        () =>
          requests.some((request) => request.path.includes(`/comments/${message.id}/deliveries/`))
            ? true
            : undefined,
        closed
      );
      return message.body;
    },
    async issueMessage(label, message, issueOptions = {}) {
      const { storedAt, issueKey = "CARD-1", target } = issueOptions;
      await relayFrame(
        `the session to take the message ${label} on ${issueKey}`,
        dispatchMessageEnvelope(sid, message.id, message.body, label, "steer", {
          issueKey,
          ...(target === undefined ? {} : { target }),
        }),
        storedAt
      );
    },
    async btw(label, message) {
      await relayFrame(
        `the session to take BTW ${label}`,
        dispatchMessageEnvelope(sid, message.id, message.body, label, "btw")
      );
    },
    async reply(messageID, what) {
      return until(
        what,
        () =>
          requests.find((request) => request.path === `/api/v1/messages/${messageID}/reply`)?.body,
        closed
      );
    },
    replied(messageID) {
      return requests.some((request) => request.path === `/api/v1/messages/${messageID}/reply`);
    },
    async lateBtw(label) {
      const body = `BTW-${label}-${randomUUID().slice(0, 8)}`;
      await until(
        "the registration that asks for consumer delivery",
        () =>
          requests.some(
            (request) =>
              request.path === "/v1/interests/subscribe" && request.body.delivery !== undefined
          )
            ? true
            : undefined,
        closed
      );
      const frame = headers();
      frame.set(RelayHeader.subject, stored());
      streamSeq += 1;
      frame.set(RelayHeader.streamSeq, String(streamSeq));
      frame.set(RelayHeader.streamID, RELAY_STREAM);
      frame.set(RelayHeader.delivered, "2");
      frame.set(RelayHeader.storedAt, new Date().toISOString());
      const inbox = createInbox();
      const answers = connection.subscribe(inbox);
      const words: string[] = [];
      void (async () => {
        for await (const word of answers) words.push(word.string());
      })();
      connection.publish(
        deliverSubject(sid),
        encoder.encode(dispatchMessageEnvelope(sid, randomUUID(), body, label, "btw")),
        { headers: frame, reply: inbox }
      );
      await until(
        `the session's done for the late BTW ${label}`,
        () => (words.includes("done") ? true : undefined),
        closed
      );
      answers.unsubscribe();
      return body;
    },
    async command(command) {
      const rpc = live;
      if (rpc === undefined) throw new Error(`omp is restarting: ${String(command.type)} not sent`);
      const id = randomUUID();
      const waiting = Promise.withResolvers<Record<string, unknown>>();
      responses.set(id, waiting);
      rpc.send({ ...command, id });
      const response = await settled(
        `omp's answer to ${String(command.type)}`,
        Promise.race([waiting.promise, rpc.closed])
      );
      if (response.success !== true) {
        throw new Error(`omp refused ${String(command.type)}: ${JSON.stringify(response)}`);
      }
      return response;
    },
    async state() {
      const response = await session.command({ type: "get_state" });
      return RpcStateSchema.parse(response.data);
    },
    async settled() {
      await until(
        "the session to settle",
        async () => ((await session.state()).isSettled ? true : undefined),
        closed
      );
    },
    async cardEntries() {
      const writer = running ? "alive" : "gone";
      const file = (await session.state()).sessionFile;
      if (file === undefined) throw new Error("get_state named no session file");
      return readCardLines(file, writer);
    },
    async journal() {
      const writer = running ? "alive" : "gone";
      const file = (await session.state()).sessionFile;
      if (file === undefined) throw new Error("get_state named no session file");
      const { read } = await waitUntil(
        `the session file ${file} to end on a finished line`,
        async () => {
          const contents = await readFile(file, "utf8");
          return writer === "gone" || endsWhole(contents) ? { read: contents } : undefined;
        }
      );
      return writtenLines(read, writer)
        .filter((line) => line.trim() !== "")
        .map((line) => JSON.parse(line) as JournalEntry);
    },
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
    async restart(signal) {
=======
    async restart(mode) {
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
      const ending = live;
      live = undefined;
      if (ending !== undefined && signal !== undefined) process.kill(ending.pid, signal);
      await ending?.end();
      const seen = registrations().length;
      if (mode?.entry !== undefined) entry = mode.entry;
      if (mode?.untyped === true) plugin = "untyped";
      if (mode?.allowRoutine === true) refusedRoutine = undefined;
      await start(["--resume", mode?.sessionID ?? (await resumeId(sessions))]);
      sid = await registered(seen);
    },
    until: (what, probe) => until(what, probe, closed),
    releaseStartup,
    startupEnded: () => startupEnd,
    async setupHeld() {
      await until(
        "the open-asks read the prompt's setup awaits",
        () => (requests.some((request) => request.path === "/api/v1/asks/open") ? true : undefined),
        closed
      );
    },
    releaseSetup,
    async heartbeats(count) {
      const due = registrations().length + count;
      await until(
        `${count} more heartbeats`,
        () => (registrations().length >= due ? true : undefined),
        closed
      );
    },
  };
  return session;
}
