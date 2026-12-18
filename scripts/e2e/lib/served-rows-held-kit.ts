// The served stack's acts and readers that c-held-status-view's rows share beyond the held rows'
// own set-ups: an agent's message and the relay's notice of a frame it gave up (H1); a restart
// and a kill of the claude-envoy server at a named point (H2); faults and the writer trace of the
// session's Dispatch proxy (H3); a Send's card on the Agents page and its Inbox thread (H4); a
// session stopped cleanly, suspended or only unlisted, and resumed (H5); the transcript cut back
// to a snapshot after a crash (H6); the prompt hook (H7); and Claude Code's own background-task
// turn through the Messages stand-in (H8).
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

// ---- H1: an agent's message, and the relay's notice -------------------------------------------

export interface AgentMessage {
  // The Envoy event id the message is stored under: the plugin's line names it (`id`), so the
  // bridge's stderr says "Envoy delivery <eventId>" and its journal's handover record has it.
  eventId: string;
  from: string;
  sentAt: number;
  body: string;
}

/** Sends `body` to `session` as another agent's message, through the run's Envoy listener with
 *  envoy-client's own send (`source: agent`), as an agent's envoy_send does. `from` is the sending
 *  session, a fresh id where none is given. */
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

/** The bridge's journal record of its handover of the delivery `id`, an agent's message or a
 *  notice, once it holds one. */
export function handoverOf(session: Session, id: string): Record<string, unknown> | undefined {
  return session.journalFile().find((record) => record.kind === "handover" && record.id === id);
}

/** The text of the line a journal handover record holds (`line`, base64), "" where it holds none. */
export function handedLine(record: Record<string, unknown>): string {
  const line = record.line;
  return typeof line === "string" ? Buffer.from(line, "base64").toString("utf8") : "";
}

/** The journal's handover records of a relay's notice that names the Envoy event `eventId`: a
 *  line whose text says the message was not shown and names that event. */
export function noticeHandovers(session: Session, eventId: string): Record<string, unknown>[] {
  return session.journalFile().filter((record) => {
    if (record.kind !== "handover") return false;
    const text = handedLine(record);
    return text.includes("message not shown") && text.includes(eventId);
  });
}

export interface RelayNotice {
  message: AgentMessage;
  // The words the prompt hook refuses, which the message holds.
  words: string;
  // How many times the hook refused a prompt holding them so far.
  refusals(): number;
  // The journal's handover records of the relay's notice of the message.
  handovers(): Record<string, unknown>[];
}

/** Has the relay give up a frame and write its notice, as it does at a frame's third failed
 *  delivery (`RELAY_ATTEMPTS_BEFORE_FAILED`, envoy-client's consumer-delivery.ts): an agent's
 *  message whose prompt the prompt hook refuses `refusals` times, each a lasting drop the bridge
 *  answers not taken. The session needs `promptHook`. The notice the relay then writes carries the
 *  message's words in its summary, after the hook has spent its refusals, so it reaches Claude
 *  Code. Returns at once; the row waits for `handovers()` where it needs the notice. */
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

// ---- H2: the claude-envoy server's restart, and its kill at a named point --------------------

/** The name the launch's MCP document gives the claude-envoy server (claudelaunch.MCPServer). */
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

/** Writes one control request of Claude Code's SDK protocol on the running Claude Code's stdin,
 *  through a write end of that pipe opened by /proc/<pid>/fd/0, beside the bridge's own writes.
 *  The line is shorter than PIPE_BUF, so the one write lands whole between the bridge's lines.
 *  Claude Code's answer goes to the bridge, which acts on no control answer it did not ask for
 *  (claudebridge's controlResponse). */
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
  // When the old server was killed, where it was.
  killedAt?: number;
  reconnectAt: number;
  registeredAt: number;
}

/** Asks Claude Code to reconnect the claude-envoy server (`mcp_reconnect`), whose old process has
 *  ended or ends then, and waits for the new process and for its registration at the listener. */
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
  // Claude Code may start the server through a launcher whose command line names the same
  // script and which ends once the server runs: the server is the process that stays, named by
  // two reads half a second apart.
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

/** Restarts the claude-envoy server while Claude Code and the bridge run on: Claude Code closes
 *  the old process and starts a new one on `mcp_reconnect`, as a person's /mcp reconnect does;
 *  with `kill`, the old process is killed (SIGKILL) first, so it saves nothing more. The new
 *  server reads the old one's saved state from the plugin data directory. */
export async function restartPlugin(
  ctx: RowContext,
  session: Session,
  options: { kill?: boolean } = {}
): Promise<PluginRestart> {
  const old = session.plugin();
  if (!old) throw new Error("no claude-envoy server of the session runs to restart");
  if (!options.kill) return reconnect(ctx, session, old);
  session.signal(old, "SIGKILL", "claude-envoy");
  const killedAt = Date.now();
  await waitFor("the killed claude-envoy server to end", () => !alive(old), 10_000, 50);
  return reconnect(ctx, session, old, killedAt);
}

export interface PluginKill extends PluginRestart {
  frozenAt: number;
  // The bridge's lines that an ack of a settled or refused line became durable, while the
  // server was stopped: none, since a stopped server reads nothing.
  ackedWhileFrozen: string[];
}

/** Kills the claude-envoy server after the bridge's settled or refused line and before its
 *  acknowledgement: the server is stopped (SIGSTOP) now, so it reads and acknowledges nothing;
 *  once `sent` holds (the row's word that the bridge has sent its line, such as the durable take
 *  or refusal that line follows) it is continued (SIGCONT) and killed (SIGKILL) back to back, and
 *  restarted (`mcp_reconnect`). The session's process group must hold no stopped member when the
 *  server exits: under gVisor that exit hangs up the whole group (SIGHUP), the bridge and Claude
 *  Code with it. The kill follows the continue too closely for the server to act on what it reads. */
export async function killPluginBeforeAck(
  ctx: RowContext,
  session: Session,
  sent: () => boolean | Promise<boolean>,
  capMs = 120_000
): Promise<PluginKill> {
  const old = session.plugin();
  if (!old) throw new Error("no claude-envoy server of the session runs to kill");
  session.signal(old, "SIGSTOP", "claude-envoy");
  const frozenAt = Date.now();
  try {
    await waitFor(
      "the bridge's line that the stopped claude-envoy server must not acknowledge",
      sent,
      capMs,
      100
    );
  } catch (error) {
    session.signal(old, "SIGCONT", "claude-envoy");
    throw error;
  }
  const ackedWhileFrozen = session
    .lines(/the \S+ line of Envoy delivery \S+ is acknowledged/, frozenAt)
    .map((line) => line.line);
  if (!alive(old)) throw new Error("claude-envoy is not running");
  process.kill(old.pid, "SIGCONT");
  process.kill(old.pid, "SIGKILL");
  const killedAt = Date.now();
  ctx.record.emit({
    kind: "signal",
    session: session.id,
    what: "claude-envoy",
    signal: "SIGCONT, then SIGKILL",
    ...old,
  });
  await waitFor("the killed claude-envoy server to end", () => !alive(old), 10_000, 50);
  return { ...(await reconnect(ctx, session, old, killedAt)), frozenAt, ackedWhileFrozen };
}

export interface ReplyKill {
  rule: DispatchRule;
  // Waits for the server's reply post to be held, kills the server, ends the post as `drop`
  // (at `request` it never reaches Dispatch; at `response` Dispatch took it and the server never
  // learns it), and restarts the server.
  kill(capMs?: number): Promise<PluginKill & { held: DispatchExchange }>;
  // Ends the hold, forwarding what it holds, where the row ends before `kill`.
  end(): void;
}

/** Arms the kill of the claude-envoy server while its reply post runs: before the row's act that
 *  makes the server post a reply (`/api/v1/messages/<id>/reply`, of `message` where given), the
 *  session's Dispatch proxy holds the server's post before Dispatch (`request`) or Dispatch's
 *  answer to it (`response`). */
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

// ---- H3: the session's Dispatch proxy ------------------------------------------------------------

/** The held reports: an attempt's (`/api/v{1,2}/messages/<id>/deliveries/<n>/held-reports`) and
 *  the session's count (`/api/v{1,2}/agents/<session>/held-reports`). The bridge posts version 2,
 *  and envoy-client's own writers (`setMessageDeliveryHeld`, `setSessionHeld`) version 1, so a
 *  writer other than the bridge is seen on either. */
export const HELD_REPORT_ROUTE =
  /^\/api\/v[12]\/(?:agents\/[^/]+|messages\/[^/]+\/deliveries\/\d+)\/held-reports$/;

/** A reply to a Send, the bridge's or the claude-envoy server's. */
export const REPLY_ROUTE = /^\/api\/v1\/messages\/[^/]+\/reply$/;

/** The session's Dispatch proxy; a run with --no-dispatch-proxy has none, and a row that needs it
 *  fails as a step of the rig. */
export function proxyOf(session: Session): DispatchProxy {
  if (!session.dispatchProxy)
    throw new Error("the run has no Dispatch proxy (--no-dispatch-proxy), which this row needs");
  return session.dispatchProxy;
}

/** A fault of the session's Dispatch proxy on the POSTs to `routes` (the held reports, the
 *  replies, or any path), from `caller` where given, until the rule's `end`. */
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
  // The report's body as sent: `held_reason`, and the count of a session report.
  report: Record<string, unknown>;
}

/** Every held report that reached the session's Dispatch proxy, with the process that sent it
 *  (`caller`), the proxy's outcome and Dispatch's status. M4's writer trace is that every one's
 *  `caller.role` is `bridge`. */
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

// ---- H4: a Send's card and its Inbox thread ---------------------------------------------------

/** What a surface shows of a Send now: its whole text, and the labels of its buttons and links. */
export interface ShownSend {
  text: string;
  controls: string[];
}

export interface SendSurface {
  page: Page;
  /** What the surface shows of the Send now, or undefined while it shows none. */
  read(): Promise<ShownSend | undefined>;
  /** Loads the surface again, as a person's reload does. */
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

/** The card of the person's Send `message` to `session` on Dispatch's Agents page: the page
 *  narrowed to the session (`?q=`), its row opened, its older exchanges shown where the card is
 *  among them, and the card read (`li[data-turn="message:<id>"]`, TargetedMessageCard). */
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

/** The Inbox thread of the person's Send `message` (ThreadBody, `inbox-thread-agent`), selected by
 *  the Inbox's address (`/?item=agent:<id>`): the thread a session's reply to the Send opens in
 *  the person's Inbox. */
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

// ---- H5: a session that leaves the live list, and its resume -----------------------------------

/** Stops the session cleanly, as `close` does (the bridge's stdin closes), keeping everything it
 *  wrote; gives when. */
export async function stopCleanly(session: Session): Promise<number> {
  const at = Date.now();
  await session.close();
  return at;
}

// The grace a stopped claim's agent has before its kill (internal/shim, MinStopGrace).
const SUSPEND_GRACE_MS = 9_000;

/** Suspends the session as the daemon's stop of a claim does, keeping its session: the bridge is
 *  sent SIGTERM, and its process group SIGKILL if it has not ended within the grace. Gives when. */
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
  /** Continues the claude-envoy server, whose next beat lists the session again, and waits for
   *  that registration. */
  relist(): Promise<number>;
}

/** Drops the session from the listener's live list alone: the claude-envoy server is stopped
 *  (SIGSTOP), so its beats stop and the session reads unresponsive, then gone, while the bridge
 *  and Claude Code run on. */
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

/** Resumes a session stopped cleanly or suspended: its next bridge, on the same session
 *  (`--resume`), and its registration. Gives when it started. */
export async function resume(session: Session): Promise<number> {
  const at = Date.now();
  session.launch();
  await session.registered(120_000, at);
  return at;
}

// ---- H6: the transcript cut back to a snapshot ----------------------------------------------------

export interface TranscriptCut {
  path: string;
  bytes: Buffer;
  // The uuid of the snapshot's last row, which a resume continues from.
  leaf: string | undefined;
  /** Writes the snapshot back over the transcript, as the launcher's restore of a save that held
   *  it does (crash rig, restore_projects); only while no Claude Code of the session runs. */
  restore(): void;
}

/** A snapshot of the session's transcript now, before the turn whose rows a crash is to lose. */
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

// ---- H7: the prompt hook ---------------------------------------------------------------------------

export interface HookRun {
  event: "start" | "refused" | "end";
  at: number;
  pid: number;
  prompt: string;
}

export interface PromptHook {
  runs(): HookRun[];
  /** The first start of the hook on a prompt holding `words`. */
  started(words: string): HookRun | undefined;
  /** Refuses a prompt holding `words` the next `times` times (exit 2, a block). */
  refuse(words: string, times?: number): void;
  /** Runs `seconds` on each prompt holding `words`, Claude Code's prompt check waiting on it. */
  slow(words: string, seconds: number): void;
  /** Holds each prompt holding `words` until the call it gives back, two minutes at most. */
  hold(words: string): () => void;
}

/** The prompt hook of a session started with `promptHook`. `words` name a file of the hook's
 *  directory, so they are a token's characters alone. */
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

// ---- H8: Claude Code's own background-task turn ----------------------------------------------------

export interface BackgroundTask {
  // The token of the task, in its description, which the notice of its end names, so the
  // stand-in answers Claude Code's own turn for it from the plan set for this token.
  token: string;
  starter: SentMessage;
  // The file the task writes as it ends.
  marker: string;
  seconds: number;
  finished(): boolean;
  /** The request of the turn Claude Code started by itself for this task, once it came. */
  ownTurn(): ProviderRequest | undefined;
  /** Lets the stand-in answer that turn, where its plan holds it. */
  release(): void;
}

/** Starts a background Bash task through the stand-in: a Send whose answer is a Bash call with
 *  run_in_background (`sleep <seconds>; touch <marker>`, its description naming the task's token),
 *  whose end Claude Code tells its model in a turn of its own (`<task-notification>`), which the
 *  bridge reports as a turn it did not ask for. The stand-in answers that turn as `ownTurn` says,
 *  held until `release` by default. */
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
  // The Send whose turn the task ended in.
  a: SentMessage;
  // What `sendAhead` gave.
  ahead: T;
}

/** Claude Code's own background-task turn running ahead of the row's Sends, as the crash rig's
 *  behind_own_turn sets it up: a background task, then a Send A whose answer the stand-in holds
 *  until the task has ended, so the task's notice waits for A's turn, which has no tool call to
 *  fold it into; then `sendAhead`, whose Sends wait in the bridge behind A; then A's answer, at
 *  whose result the bridge hands those Sends over while Claude Code starts its own turn for the
 *  task, and they wait in Claude Code's queue behind it. Returns once the stand-in has that turn's
 *  request, whose answer the task's plan holds by default. */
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
  // Claude Code queues the task's notice once it reads the task's end.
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

/** How many inputs wait in Claude Code's own queue, by its transcript's queue-operation rows: the
 *  enqueues less the dequeues and removals (the crash rig's `enqueued`). */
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
