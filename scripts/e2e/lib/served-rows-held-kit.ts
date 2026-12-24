import {
  closeSync,
  constants,
  existsSync,
  openSync,
  readFileSync,
  unlinkSync,
  writeFileSync,
  writeSync,
} from "node:fs";
import { join } from "node:path";
import type { Locator, Page } from "../../../packages/dispatch/node_modules/@playwright/test";
import { bearerCredential } from "../../../packages/envoy-client/src/bearer";
import { createEnvoyClient } from "../../../packages/envoy-client/src/transport";
import type {
  CallerRole,
  DispatchAction,
  DispatchExchange,
  DispatchProxy,
  DispatchRule,
} from "./served-rows-dispatch-proxy";
import type { Plan, ProviderRequest } from "./served-rows-provider";
import type { RowContext } from "./served-rows-run";
import type { Session } from "./served-rows-session";
import { field, jsonLines, sleep, token, waitFor } from "./served-rows-stack";
import type { LiveView, SentMessage } from "./served-rows-view";
import { alive, type OwnedProcess } from "./session-recovery-host";

export interface AgentMessage {
  eventId: string;
  from: string;
  sentAt: number;
  body: string;
}

export async function sendAgentMessage(
  ctx: RowContext,
  session: Session,
  body: string,
  options: { from?: string } = {}
): Promise<AgentMessage> {
  const client = createEnvoyClient({
    baseUrl: ctx.stack.envoy,
    fetch: globalThis.fetch,
    credential: bearerCredential(readFileSync(ctx.stack.envoyTokenFile, "utf8").trim()),
  });
  const from = options.from ?? crypto.randomUUID();
  const sentAt = Date.now();
  const result = await client.send({
    source: "agent",
    sourceSessionID: from,
    targetSessionID: session.id,
    message: body,
  });
  if (!("envelope" in result))
    throw new Error(
      `the listener stored no agent message for ${session.id}: ${JSON.stringify(result)}`
    );
  const message = { eventId: result.envelope.event_id, from, sentAt, body };
  ctx.record.emit({ kind: "agent-message", session: session.id, ...message });
  return message;
}

export function handoverOf(session: Session, id: string): Record<string, unknown> | undefined {
  return session.journalFile().find((record) => record.kind === "handover" && record.id === id);
}

export function handedLine(record: Record<string, unknown>): string {
  const line = record.line;
  return typeof line === "string" ? Buffer.from(line, "base64").toString("utf8") : "";
}

export function noticeHandovers(session: Session, eventId: string): Record<string, unknown>[] {
  return session.journalFile().filter((record) => {
    if (record.kind !== "handover") return false;
    const text = handedLine(record);
    return text.includes("message not shown") && text.includes(eventId);
  });
}

export interface RelayNotice {
  message: AgentMessage;
  words: string;
  refusals(): number;
  handovers(): Record<string, unknown>[];
}

export async function relayNotice(
  ctx: RowContext,
  session: Session,
  refusals = 3
): Promise<RelayNotice> {
  const hook = promptHook(session);
  const words = token("NOTICE");
  hook.refuse(words, refusals);
  const message = await sendAgentMessage(
    ctx,
    session,
    `Served rows agent message ${words}: reply with ${words}.`
  );
  return {
    message,
    words,
    refusals: () =>
      hook.runs().filter((run) => run.event === "refused" && run.prompt.includes(words)).length,
    handovers: () => noticeHandovers(session, message.eventId),
  };
}

export function pluginServerName(session: Session): string {
  const document: unknown = JSON.parse(readFileSync(join(session.config, "mcp.json"), "utf8"));
  const servers = field(document, "mcpServers");
  for (const [name, server] of Object.entries(
    typeof servers === "object" && servers !== null ? servers : {}
  )) {
    const args = field(server, "args");
    if (Array.isArray(args) && args.some((arg) => String(arg).endsWith("dist/envoy-channel.js")))
      return name;
  }
  throw new Error("the session's MCP document names no claude-envoy server");
}

export function controlClaude(ctx: RowContext, session: Session, request: object): string {
  const claude = session.claude();
  if (!claude) throw new Error("no Claude Code of the session runs to take a control request");
  const id = `served-rows-${crypto.randomUUID().slice(0, 8)}`;
  const line = `${JSON.stringify({ type: "control_request", request_id: id, request })}\n`;
  if (Buffer.byteLength(line) >= 4096)
    throw new Error("the control request is too long to write whole");
  const fd = openSync(`/proc/${claude.pid}/fd/0`, constants.O_WRONLY);
  try {
    writeSync(fd, line);
  } finally {
    closeSync(fd);
  }
  ctx.record.emit({
    kind: "claude-control",
    session: session.id,
    requestId: id,
    request,
    ...claude,
  });
  return id;
}

export interface PluginRestart {
  old: OwnedProcess;
  fresh: OwnedProcess;
  killedAt?: number;
  reconnectAt: number;
  registeredAt: number;
}

async function reconnect(
  ctx: RowContext,
  session: Session,
  old: OwnedProcess,
  killedAt?: number
): Promise<PluginRestart> {
  const reconnectAt = Date.now();
  controlClaude(ctx, session, { subtype: "mcp_reconnect", serverName: pluginServerName(session) });
  const isNew = (plugin: OwnedProcess | undefined) =>
    plugin !== undefined && (plugin.pid !== old.pid || plugin.start !== old.start);
  await waitFor(
    "Claude Code to start a new claude-envoy server",
    () => isNew(session.plugin()),
    60_000,
    100
  );
  await waitFor("the old claude-envoy server to end", () => !alive(old), 30_000, 100);
  await session.registered(120_000, Date.now());
  let seen: OwnedProcess | undefined;
  const fresh = await waitFor(
    "the new claude-envoy server to be the one that stays",
    () => {
      const plugin = session.plugin();
      const stays = isNew(plugin) && plugin?.pid === seen?.pid && plugin?.start === seen?.start;
      seen = plugin;
      return stays ? plugin : undefined;
    },
    30_000,
    500
  );
  const restart = {
    old,
    fresh,
    ...(killedAt === undefined ? {} : { killedAt }),
    reconnectAt,
    registeredAt: Date.now(),
  };
  ctx.record.emit({ kind: "plugin-restart", session: session.id, ...restart });
  return restart;
}

export async function restartPlugin(
  ctx: RowContext,
  session: Session,
  options: { kill?: boolean; between?: () => void | Promise<void> } = {}
): Promise<PluginRestart> {
  const old = session.plugin();
  if (!old) throw new Error("no claude-envoy server of the session runs to restart");
  if (!options.kill) return reconnect(ctx, session, old);
  session.signal(old, "SIGKILL", "claude-envoy");
  const killedAt = Date.now();
  await waitFor("the killed claude-envoy server to end", () => !alive(old), 10_000, 50);
  await options.between?.();
  return reconnect(ctx, session, old, killedAt);
}

export interface PluginKill extends PluginRestart {
  frozenAt: number;
  ackedWhileFrozen: string[];
}

export interface ReplyKill {
  rule: DispatchRule;
  kill(capMs?: number): Promise<PluginKill & { held: DispatchExchange }>;
  end(): void;
}

export function armReplyKill(
  ctx: RowContext,
  session: Session,
  at: "request" | "response",
  message?: string
): ReplyKill {
  const path =
    message === undefined
      ? REPLY_ROUTE
      : new RegExp(`^/api/v1/messages/${message.replace(/[^0-9a-f-]/gi, "")}/reply$`);
  const rule = proxyOf(session).rule(
    { method: "POST", path, caller: "plugin" },
    { kind: "hold", at }
  );
  return {
    rule,
    end: () => rule.end(),
    async kill(capMs = 120_000) {
      const held = await waitFor(
        "the claude-envoy server's reply post to be held",
        () => rule.held()[0],
        capMs,
        100
      );
      const old = session.plugin();
      if (!old) throw new Error("no claude-envoy server of the session runs to kill");
      const frozenAt = Date.now();
      session.signal(old, "SIGKILL", "claude-envoy");
      const killedAt = Date.now();
      rule.release("drop");
      rule.end();
      await waitFor("the killed claude-envoy server to end", () => !alive(old), 10_000, 50);
      const restart = await reconnect(ctx, session, old, killedAt);
      return { ...restart, frozenAt, ackedWhileFrozen: [], held };
    },
  };
}

export const HELD_REPORT_ROUTE =
  /^\/api\/v[12]\/(?:agents\/[^/]+|messages\/[^/]+\/deliveries\/\d+)\/held-reports$/;

export const REPLY_ROUTE = /^\/api\/v1\/messages\/[^/]+\/reply$/;

export function proxyOf(session: Session): DispatchProxy {
  if (!session.dispatchProxy)
    throw new Error("the run has no Dispatch proxy (--no-dispatch-proxy), which this row needs");
  return session.dispatchProxy;
}

export function dispatchFault(
  session: Session,
  routes: "held" | "replies" | RegExp,
  action: DispatchAction,
  caller?: CallerRole
): DispatchRule {
  const path = routes === "held" ? HELD_REPORT_ROUTE : routes === "replies" ? REPLY_ROUTE : routes;
  return proxyOf(session).rule({ method: "POST", path, ...(caller ? { caller } : {}) }, action);
}

export interface HeldReport extends DispatchExchange {
  report: Record<string, unknown>;
}

export function heldReports(session: Session): HeldReport[] {
  return proxyOf(session)
    .exchanges.filter(
      (exchange) => exchange.method === "POST" && HELD_REPORT_ROUTE.test(exchange.path)
    )
    .map((exchange) => {
      let report: Record<string, unknown> = {};
      try {
        const parsed: unknown = JSON.parse(exchange.body ?? "{}");
        if (typeof parsed === "object" && parsed !== null)
          report = parsed as Record<string, unknown>;
      } catch {}
      return { ...exchange, report };
    });
}

export interface ShownSend {
  text: string;
  controls: string[];
}

export interface SendSurface {
  page: Page;
  read(): Promise<ShownSend | undefined>;
  reload(): Promise<void>;
  shot(name: string): Promise<string>;
}

async function shown(locator: Locator): Promise<ShownSend | undefined> {
  if ((await locator.count()) === 0) return undefined;
  const first = locator.first();
  return {
    text: await first.innerText(),
    controls: (
      await first
        .locator('button,[role="button"],a')
        .evaluateAll((elements) =>
          elements.map((element) =>
            (element.getAttribute("aria-label") || element.textContent || "").trim()
          )
        )
    ).filter((label) => label !== ""),
  };
}

function surface(
  ctx: RowContext,
  page: Page,
  open: () => Promise<void>,
  locate: () => Promise<Locator>
): SendSurface {
  let shots = 0;
  return {
    page,
    read: async () => shown(await locate()),
    reload: open,
    async shot(name) {
      const path = join(ctx.dir, `${String(++shots).padStart(2, "0")}-${name}.png`);
      await page.screenshot({ path, fullPage: false });
      ctx.record.emit({ kind: "screenshot", name, path });
      return path;
    },
  };
}

export async function openCard(
  ctx: RowContext,
  session: Session,
  message: string
): Promise<SendSurface> {
  const page = await ctx.page();
  const row = page.locator(`[data-agent-row="${session.id}"]`);
  const card = page.locator(`li[data-turn="message:${message}"]`);
  const open = async () => {
    await page.goto(`${ctx.stack.dispatch}/agents?q=${encodeURIComponent(session.id)}`, {
      waitUntil: "domcontentloaded",
    });
    await row.waitFor({ timeout: 60_000 });
    const toggle = row.locator("[data-agent-toggle]").first();
    if ((await toggle.getAttribute("aria-expanded")) !== "true") await toggle.click();
  };
  const locate = async () => {
    if ((await card.count()) === 0) {
      const older = row.getByRole("button", { name: /^Show \d+ older$/ });
      if (
        (await older.count()) > 0 &&
        (await older.first().getAttribute("aria-expanded")) !== "true"
      )
        await older.first().click();
    }
    return card;
  };
  await open();
  ctx.record.emit({ kind: "card-open", session: session.id, message });
  return surface(ctx, page, open, locate);
}

export async function openInboxThread(ctx: RowContext, message: string): Promise<SendSurface> {
  const page = await ctx.page();
  const thread = page.locator(
    `[data-testid="inbox-thread-agent"]:has([data-inbox-thread-turn="${message}"])`
  );
  const open = async () => {
    await page.goto(`${ctx.stack.dispatch}/?item=${encodeURIComponent(`agent:${message}`)}`, {
      waitUntil: "domcontentloaded",
    });
  };
  await open();
  ctx.record.emit({ kind: "inbox-thread-open", message });
  return surface(ctx, page, open, async () => thread);
}

export async function stopCleanly(session: Session): Promise<number> {
  const at = Date.now();
  await session.close();
  return at;
}

const SUSPEND_GRACE_MS = 9_000;

export async function suspend(session: Session): Promise<number> {
  const bridge = session.bridge;
  if (!bridge || !alive(bridge)) throw new Error("the session's bridge is not running");
  const members = [bridge, session.claude(), session.plugin()].filter(
    (member): member is OwnedProcess => member !== undefined
  );
  const at = Date.now();
  session.signal(bridge, "SIGTERM", "the bridge");
  const ended = await waitFor(
    "the suspended session to end",
    () => members.every((m) => !alive(m)),
    SUSPEND_GRACE_MS,
    100
  )
    .then(() => true)
    .catch(() => false);
  if (!ended) {
    process.kill(-bridge.pid, "SIGKILL");
    for (const member of members) if (alive(member)) process.kill(member.pid, "SIGKILL");
    await waitFor(
      "the suspended session's kill",
      () => members.every((m) => !alive(m)),
      20_000,
      100
    );
  }
  return at;
}

export interface Unlisted {
  plugin: OwnedProcess;
  at: number;
  relist(): Promise<number>;
}

export function unlist(session: Session): Unlisted {
  const plugin = session.plugin();
  if (!plugin) throw new Error("no claude-envoy server of the session runs to stop");
  session.signal(plugin, "SIGSTOP", "claude-envoy");
  return {
    plugin,
    at: Date.now(),
    async relist() {
      session.signal(plugin, "SIGCONT", "claude-envoy");
      const at = Date.now();
      await session.registered(120_000, at);
      return at;
    },
  };
}

export async function resume(session: Session): Promise<number> {
  const at = Date.now();
  session.launch();
  await session.registered(120_000, at);
  return at;
}

export interface TranscriptCut {
  path: string;
  bytes: Buffer;
  leaf: string | undefined;
  restore(): void;
}

export function cutTranscript(ctx: RowContext, session: Session): TranscriptCut {
  const path = session.transcriptPath;
  if (!path) throw new Error("the session has no transcript yet");
  const bytes = readFileSync(path);
  const rows = jsonLines(path);
  const leaf = rows
    .map((row) => row.uuid)
    .filter((uuid): uuid is string => typeof uuid === "string")
    .at(-1);
  ctx.record.emit({
    kind: "transcript-cut",
    session: session.id,
    bytes: bytes.length,
    rows: rows.length,
    leaf,
  });
  return {
    path,
    bytes,
    leaf,
    restore() {
      if (session.claude()) throw new Error("Claude Code of the session still runs");
      writeFileSync(path, bytes);
      ctx.record.emit({
        kind: "transcript-restored",
        session: session.id,
        bytes: bytes.length,
        leaf,
      });
    },
  };
}

export interface HookRun {
  event: "start" | "refused" | "end";
  at: number;
  pid: number;
  prompt: string;
}

export interface PromptHook {
  runs(): HookRun[];
  started(words: string): HookRun | undefined;
  refuse(words: string, times?: number): void;
  slow(words: string, seconds: number): void;
  hold(words: string): () => void;
}

export function promptHook(session: Session): PromptHook {
  if (!session.options.promptHook) throw new Error("the session was started without promptHook");
  const file = (kind: string, words: string) => {
    if (!/^[A-Za-z0-9_.-]+$/.test(words)) throw new Error(`the hook's words name a file: ${words}`);
    return join(session.promptHookDir, `${kind}-${words}`);
  };
  const runs = () => jsonLines(session.promptHookRuns) as unknown as HookRun[];
  return {
    runs,
    started: (words) => runs().find((run) => run.event === "start" && run.prompt.includes(words)),
    refuse: (words, times = 1) => writeFileSync(file("refuse", words), String(times)),
    slow: (words, seconds) => writeFileSync(file("slow", words), String(seconds)),
    hold(words) {
      const path = file("hold", words);
      writeFileSync(path, "");
      return () => {
        if (existsSync(path)) unlinkSync(path);
      };
    },
  };
}

export interface BackgroundTask {
  token: string;
  starter: SentMessage;
  marker: string;
  seconds: number;
  finished(): boolean;
  ownTurn(): ProviderRequest | undefined;
  release(): void;
}

export async function startBackgroundTask(
  ctx: RowContext,
  view: LiveView,
  options: { seconds?: number; ownTurn?: Plan } = {}
): Promise<BackgroundTask> {
  const task = token("BG");
  const starter = token("BGSTART");
  const seconds = options.seconds ?? 10;
  const marker = join(ctx.dir, `background-${task}`);
  ctx.provider.plan(starter, {
    kind: "tool",
    background: true,
    command: `sleep ${seconds}; touch ${marker} # ${task}`,
    description: `served rows background task ${task}`,
  });
  ctx.provider.plan(task, options.ownTurn ?? { kind: "hold" });
  const sent = await view.send(`Background task: start it and reply with ${starter}.`);
  ctx.record.emit({ kind: "background-task", token: task, starter: sent.id, seconds, marker });
  return {
    token: task,
    starter: sent,
    marker,
    seconds,
    finished: () => existsSync(marker),
    ownTurn: () => ctx.provider.taskNotices().find((request) => request.tokens.includes(task)),
    release: () => ctx.provider.release(task),
  };
}

export interface OwnTurnAhead<T> {
  task: BackgroundTask;
  a: SentMessage;
  ahead: T;
}

export async function ownTurnAhead<T>(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  sendAhead: () => Promise<T>,
  options: { seconds?: number; ownTurn?: Plan } = {}
): Promise<OwnTurnAhead<T>> {
  const ended = session.turnsEnded();
  const task = await startBackgroundTask(ctx, view, options);
  await waitFor(
    "the background task's starter turn to end",
    () => session.turnsEnded() > ended,
    60_000,
    100
  );
  if (task.finished())
    throw new Error(`the background task ended before A was sent: ${task.seconds} s is too short`);
  const a = token("A");
  ctx.provider.plan(a, { kind: "hold" });
  const sentA = await view.send(`Own-turn row A: reply with ${a}.`);
  await waitFor("the stand-in to hold A's answer", () => ctx.provider.holding(a), 60_000);
  await waitFor(
    "the background task to end",
    () => task.finished(),
    task.seconds * 1000 + 30_000,
    100
  );
  await sleep(1500);
  const ahead = await sendAhead();
  ctx.provider.release(a);
  await waitFor(
    "the stand-in to get the request of Claude Code's own turn for the task",
    () => task.ownTurn(),
    60_000,
    100
  );
  return { task, a: sentA, ahead };
}

export function queuedInClaude(session: Session): number {
  const ops = session
    .transcript()
    .filter((row) => row.type === "queue-operation")
    .map((row) => row.operation);
  return (
    ops.filter((op) => op === "enqueue").length -
    ops.filter((op) => op === "dequeue" || op === "remove").length
  );
}
