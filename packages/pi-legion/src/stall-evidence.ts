import { readdir, readFile } from "node:fs/promises";
import path from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { isLegionProjectToken, type LegionStepRole, roleToken, roleTopic } from "@legion/contracts";
import type { LegionOwed } from "@legion/contracts/legion-api";
import { cutText } from "@legion/contracts/text-cut";
import type { EnabledEnvoySettings } from "@legion/envoy-client/envoy-settings";
import { messageFor } from "@legion/envoy-client/errors";
import {
  createEnvoyClient,
  type EnvoyApiError,
  type EnvoyFetch,
  lastAnswerOf,
} from "@legion/envoy-client/transport";
import type { OwedInput } from "@legion/pi-shared/daemon-client";
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops";
import {
  type EnvoyPublish,
  finalRefusal,
  OWED_READ_BOUND_MS,
  readOwedWithin,
} from "@legion/pi-shared/phase-reminder";
import type {
  ToolCallEvent,
  ToolExecutionEndEvent,
  ToolExecutionStartEvent,
} from "@legion/pi-shared/pi-types";
import { integerSetting } from "@legion/pi-shared/stall-limits";
import type { LegionSessionKind } from "./classify";

const CLOCK_TICKS_PER_SECOND = 100;

export const STALL_READ_ENVIRONMENT = ["PI_TOOL_CALL_ID", "PI_SESSION_FILE"] as const;

export const STALL_DIGEST_LIMIT = 512;

export const STALL_WATCH_ENTRY = "legion-stall-watch";

export const STALL_NOTICE_SWEEP_MS = 5_000;

export interface StallCall {
  readonly toolCallId: string;
  readonly toolName: string;
  readonly input: Record<string, unknown>;
  readonly startedAt: number | undefined;
  readonly deadlineMs: number | undefined;
}

type StallRule =
  | { readonly kind: "deadline"; readonly deadlineMs: number; readonly graceMs: number }
  | { readonly kind: "bound"; readonly boundMs: number };

interface StallOverdue {
  readonly rule: StallRule;
  readonly openMs: number;
  readonly pastMs: number;
}

interface StallProcess {
  readonly pid: number;
  readonly command: string;
  readonly startedAt: number;
  readonly state: string;
  readonly cpuMs: number;
  readonly toolCallId?: string;
}

type StallProcessTree =
  | { readonly read: true; readonly processes: readonly StallProcess[] }
  | { readonly read: false; readonly reason: string };

export interface StallEvidence {
  readonly call: StallCall;
  readonly overdue: StallOverdue;
  readonly tree: StallProcessTree;
}

interface StallTold {
  readonly evidenceWritten: boolean;
  readonly ownerTold: boolean;
}

interface StallNoticeLog {
  readonly debug: (message: string, context?: Record<string, unknown>) => void;
  readonly warn: (message: string, context?: Record<string, unknown>) => void;
}

interface StallTellerLog extends StallNoticeLog {
  readonly info: (message: string, context?: Record<string, unknown>) => void;
}

export interface StallTeller {
  readonly tellOverdue: (evidence: StallEvidence, stillOpen?: () => boolean) => Promise<StallTold>;
}

interface StallCallLimits {
  readonly callBoundMs: number;
  readonly callGraceMs: number;
}

export function stallCallLimits(
  env: Record<string, string | undefined>,
  log: StallNoticeLog,
  role: string | undefined
): StallCallLimits {
  const defaultBound = role === "implementer" || role === "reviewer" ? 14_400_000 : 3_600_000;
  return {
    callBoundMs: integerSetting(env, log, "LEGION_STALL_CALL_BOUND_MS", defaultBound, 0),
    callGraceMs: integerSetting(env, log, "LEGION_STALL_CALL_GRACE_MS", 300_000, 0),
  };
}

function openedCall(event: ToolCallEvent, startedAt: number | undefined): StallCall {
  const declared = event.input.timeout;
  let deadlineMs: number | undefined;
  if (event.toolName === "bash") {
    if (typeof declared !== "number" || !Number.isFinite(declared)) deadlineMs = 300_000;
    else if (declared > 0) deadlineMs = Math.min(Math.max(declared * 1_000, 1_000), 3_600_000);
  }
  return {
    toolCallId: event.toolCallId,
    toolName: event.toolName,
    input: event.input,
    startedAt,
    deadlineMs,
  };
}

interface StallNoticeObserverDeps {
  readonly now: () => number;
  readonly limits: StallCallLimits;
  readonly isIdle: () => boolean;
  readonly tree: () => StallProcessTree | Promise<StallProcessTree>;
  readonly teller: StallTeller;
  readonly log: StallNoticeLog;
}

export interface StallNoticeObserver {
  readonly callRequested: (event: ToolCallEvent) => void;
  readonly executionStarted: (event: ToolExecutionStartEvent) => void;
  readonly executionEnded: (event: ToolExecutionEndEvent) => void;
  readonly turnEnded: () => void;
  readonly sweep: () => Promise<void>;
}

export function createStallNoticeObserver(deps: StallNoticeObserverDeps): StallNoticeObserver {
  const calls = new Map<string, StallCall>();
  const observed = new WeakSet<StallCall>();
  let sweeping = false;
  const watching = deps.limits.callBoundMs !== 0;

  return {
    callRequested: (event: ToolCallEvent): void => {
      if (watching) calls.set(event.toolCallId, openedCall(event, undefined));
    },
    executionStarted: (event: ToolExecutionStartEvent): void => {
      if (!watching) return;
      const existing = calls.get(event.toolCallId);
      if (existing?.startedAt !== undefined) return;
      if (existing !== undefined) {
        calls.set(event.toolCallId, { ...existing, startedAt: deps.now() });
        return;
      }
      const input =
        typeof event.args === "object" && event.args !== null && !Array.isArray(event.args)
          ? (event.args as Record<string, unknown>)
          : {};
      calls.set(event.toolCallId, openedCall({ ...event, input }, deps.now()));
    },
    executionEnded: ({ toolCallId }: ToolExecutionEndEvent): void => {
      calls.delete(toolCallId);
    },
    turnEnded: (): void => {
      calls.clear();
    },
    sweep: async (): Promise<void> => {
      if (sweeping || calls.size === 0 || deps.isIdle()) return;
      sweeping = true;
      try {
        const now = deps.now();
        for (const [toolCallId, call] of [...calls]) {
          if (call.startedAt === undefined || observed.has(call)) continue;
          const rule: StallRule =
            call.deadlineMs === undefined
              ? { kind: "bound", boundMs: deps.limits.callBoundMs }
              : { kind: "deadline", deadlineMs: call.deadlineMs, graceMs: deps.limits.callGraceMs };
          const openMs = now - call.startedAt;
          const pastMs = openMs - allowedMs(rule);
          if (pastMs <= 0) continue;
          const stillOpen = () => calls.get(toolCallId) === call && !deps.isIdle();
          if (!stillOpen()) continue;
          observed.add(call);
          let tree: StallProcessTree;
          try {
            tree = await deps.tree();
          } catch (error) {
            tree = { read: false, reason: messageFor(error) };
          }
          if (!stillOpen()) continue;
          try {
            await deps.teller.tellOverdue(
              { call, overdue: { rule, openMs, pastMs }, tree },
              stillOpen
            );
          } catch (error) {
            deps.log.warn("legion: the stall watch could not tell the owner of an overdue call", {
              toolCallId,
              error: messageFor(error),
            });
          }
        }
      } finally {
        sweeping = false;
      }
    },
  };
}

export interface StallScannedProcess extends StallProcess {
  readonly ppid: number;
  readonly cmdline: string;
  readonly environment: Readonly<Record<string, string>>;
}

export type StallProcessScan =
  | { readonly read: true; readonly processes: readonly StallScannedProcess[] }
  | { readonly read: false; readonly reason: string };

export interface StallProcessReaderDeps {
  readonly agentPid?: number;
  readonly procRoot?: string;
}

export async function readStallProcesses(
  deps: StallProcessReaderDeps = {}
): Promise<StallProcessScan> {
  const procRoot = deps.procRoot ?? "/proc";
  const agentPid = deps.agentPid ?? process.pid;
  let entries: string[];
  try {
    entries = [...new Set(await readdir(procRoot))];
  } catch (error) {
    return { read: false, reason: `${procRoot} could not be read: ${messageFor(error)}` };
  }
  const bootMs = await bootTimeMs(procRoot);
  if (bootMs === undefined) {
    return {
      read: false,
      reason:
        `neither ${path.join(procRoot, "stat")}'s btime nor ${path.join(procRoot, "uptime")} ` +
        "could be read, so no process's start time could be told",
    };
  }

  const all = new Map<number, ProcessStat>();
  const numbered = entries.filter((entry) => {
    const pid = Number.parseInt(entry, 10);
    return Number.isInteger(pid) && String(pid) === entry;
  });
  const read = await Promise.all(
    numbered.map((entry) => readTextFile(path.join(procRoot, entry, "stat")))
  );
  for (const text of read) {
    if (text === undefined) continue;
    const stat = parseProcessStat(text);
    if (stat !== undefined) all.set(stat.pid, stat);
  }
  if (!all.has(agentPid)) {
    return {
      read: false,
      reason: `${path.join(procRoot, String(agentPid))}, the agent's own process, could not be read`,
    };
  }

  const children = new Map<number, number[]>();
  for (const stat of all.values()) {
    if (stat.pid === agentPid) continue;
    const siblings = children.get(stat.ppid);
    if (siblings === undefined) children.set(stat.ppid, [stat.pid]);
    else siblings.push(stat.pid);
  }

  const processes: StallScannedProcess[] = [];
  let level = [agentPid];
  while (level.length > 0) {
    const nodes = level.flatMap((pid) => {
      const stat = all.get(pid);
      return stat === undefined ? [] : [stat];
    });
    const scanned = await Promise.all(
      nodes.map(async (stat): Promise<StallScannedProcess> => {
        const directory = path.join(procRoot, String(stat.pid));
        const { cmdline, environment } =
          stat.pid === agentPid
            ? { cmdline: await readCmdline(path.join(directory, "cmdline")), environment: {} }
            : await readWithinOneExec(directory);
        const toolCallId = environment.PI_TOOL_CALL_ID;
        return {
          pid: stat.pid,
          ppid: stat.ppid,
          command: commandOf(cmdline, stat.comm),
          cmdline: cmdline ?? "",
          startedAt: bootMs + Math.round((stat.startTicks / CLOCK_TICKS_PER_SECOND) * 1_000),
          state: stat.state,
          cpuMs: Math.round((stat.cpuTicks / CLOCK_TICKS_PER_SECOND) * 1_000),
          environment,
          ...(toolCallId === undefined ? {} : { toolCallId }),
        };
      })
    );
    for (const node of scanned) processes.push(node);
    level = nodes.flatMap((stat) => (children.get(stat.pid) ?? []).sort((a, b) => a - b));
  }
  return { read: true, processes };
}

export function stallProcessTree(scan: StallProcessScan): StallProcessTree {
  if (!scan.read) return scan;
  return {
    read: true,
    processes: scan.processes.map(({ pid, command, startedAt, state, cpuMs, toolCallId }) => ({
      pid,
      command,
      startedAt,
      state,
      cpuMs,
      ...(toolCallId === undefined ? {} : { toolCallId }),
    })),
  };
}

interface ProcessStat {
  readonly pid: number;
  readonly comm: string;
  readonly state: string;
  readonly ppid: number;
  readonly cpuTicks: number;
  readonly startTicks: number;
}

function parseProcessStat(text: string): ProcessStat | undefined {
  const open = text.indexOf("(");
  const close = text.lastIndexOf(")");
  if (open < 0 || close < open) return undefined;
  const pid = Number.parseInt(text.slice(0, open).trim(), 10);
  const fields = text
    .slice(close + 1)
    .trim()
    .split(/\s+/);
  const state = fields[0];
  const ppid = Number.parseInt(fields[1] ?? "", 10);
  const utime = Number.parseInt(fields[11] ?? "", 10);
  const stime = Number.parseInt(fields[12] ?? "", 10);
  const startTicks = Number.parseInt(fields[19] ?? "", 10);
  if (
    !Number.isInteger(pid) ||
    state === undefined ||
    !Number.isInteger(ppid) ||
    !Number.isInteger(utime) ||
    !Number.isInteger(stime) ||
    !Number.isInteger(startTicks)
  ) {
    return undefined;
  }
  return {
    pid,
    comm: text.slice(open + 1, close),
    state,
    ppid,
    cpuTicks: utime + stime,
    startTicks,
  };
}

async function bootTimeMs(procRoot: string): Promise<number | undefined> {
  const stat = await readTextFile(path.join(procRoot, "stat"));
  const btime = stat?.split("\n").find((line) => line.startsWith("btime "));
  if (btime !== undefined) {
    const seconds = Number.parseInt(btime.slice("btime ".length).trim(), 10);
    if (Number.isFinite(seconds)) return seconds * 1_000;
  }
  const uptime = await readTextFile(path.join(procRoot, "uptime"));
  const seconds = Number.parseFloat(uptime?.split(" ")[0] ?? "");
  if (Number.isFinite(seconds)) return Date.now() - seconds * 1_000;
  return undefined;
}

async function readCmdline(file: string): Promise<string | undefined> {
  try {
    return await readFile(file, "latin1");
  } catch {
    return undefined;
  }
}

function commandOf(cmdline: string | undefined, comm: string): string {
  const text = cmdline === undefined ? "" : Buffer.from(cmdline, "latin1").toString("utf8");
  const argv = text.split("\0").filter((part) => part !== "");
  return boundedText(oneLine(argv.length === 0 ? `[${comm}]` : argv.join(" ")), STALL_DIGEST_LIMIT);
}

const ONE_EXEC_TRIES = 5;

async function readWithinOneExec(
  directory: string
): Promise<{ readonly cmdline: string | undefined; readonly environment: Record<string, string> }> {
  const cmdlineFile = path.join(directory, "cmdline");
  const environFile = path.join(directory, "environ");
  for (let attempt = 1; ; attempt += 1) {
    const before = await readCmdline(cmdlineFile);
    const environment = await readEnvironment(environFile);
    const after = await readCmdline(cmdlineFile);
    if (before === after || attempt === ONE_EXEC_TRIES) return { cmdline: before, environment };
  }
}

async function readEnvironment(file: string): Promise<Record<string, string>> {
  const text = await readTextFile(file);
  const environment: Record<string, string> = {};
  if (text === undefined) return environment;
  for (const pair of text.split("\0")) {
    const split = pair.indexOf("=");
    if (split <= 0) continue;
    const name = pair.slice(0, split);
    if (!STALL_READ_ENVIRONMENT.some((wanted) => wanted === name)) continue;
    environment[name] = pair.slice(split + 1);
  }
  return environment;
}

async function readTextFile(file: string): Promise<string | undefined> {
  try {
    return await readFile(file, "utf8");
  } catch {
    return undefined;
  }
}

function oneLine(text: string): string {
  return text.replace(/\s+/g, " ").trim();
}

export function boundedText(text: string, limit: number): string {
  if (text.length <= limit) return text;
  const marker = `… (${text.length} characters in all)`;
  if (marker.length >= limit) return cutText(text, limit);
  return cutText(text, limit - marker.length) + marker;
}

export function stallArgumentsDigest(
  input: Record<string, unknown>,
  limit: number = STALL_DIGEST_LIMIT
): string {
  const parts = Object.entries(input).map(([name, value]) => `${name}=${renderArgument(value)}`);
  return boundedText(oneLine(parts.join(" ")), limit);
}

function renderArgument(value: unknown): string {
  try {
    return JSON.stringify(value) ?? String(value);
  } catch (error) {
    return `<unreadable: ${messageFor(error)}>`;
  }
}

export interface StallEvidenceProcess {
  readonly pid: number;
  readonly command: string;
  readonly startedAt: string;
  readonly state: string;
  readonly cpuMs: number;
  readonly toolCallId?: string;
}

export type StallEvidenceTree =
  | { readonly read: true; readonly processes: readonly StallEvidenceProcess[] }
  | { readonly read: false; readonly reason: string };

export interface StallEvidenceRecord {
  readonly kind: "evidence";
  readonly at: string;
  readonly session: LegionSessionKind["kind"];
  readonly issue?: string;
  readonly role?: LegionStepRole;
  readonly toolCallId: string;
  readonly tool: string;
  readonly arguments: string;
  readonly startedAt: string | null;
  readonly openMs: number;
  readonly allowedMs: number;
  readonly rule: StallRule;
  readonly tree: StallEvidenceTree;
}

export interface StallSessionIdentity {
  readonly session: LegionSessionKind;
  readonly claim: ClaimCapability | undefined;
}

function allowedMs(rule: StallRule): number {
  return rule.kind === "deadline" ? rule.deadlineMs + rule.graceMs : rule.boundMs;
}

export function stallEvidenceRecord(
  evidence: StallEvidence,
  at: number,
  who: StallSessionIdentity
): StallEvidenceRecord {
  const { call, overdue, tree } = evidence;
  return {
    kind: "evidence",
    at: new Date(at).toISOString(),
    session: who.session.kind,
    ...(who.claim === undefined ? {} : { issue: who.claim.issue, role: who.claim.role }),
    toolCallId: call.toolCallId,
    tool: call.toolName,
    arguments: stallArgumentsDigest(call.input),
    startedAt: call.startedAt === undefined ? null : new Date(call.startedAt).toISOString(),
    openMs: overdue.openMs,
    allowedMs: allowedMs(overdue.rule),
    rule: overdue.rule,
    tree: tree.read
      ? {
          read: true,
          processes: tree.processes.map((process) => ({
            pid: process.pid,
            command: process.command,
            startedAt: new Date(process.startedAt).toISOString(),
            state: process.state,
            cpuMs: process.cpuMs,
            ...(process.toolCallId === undefined ? {} : { toolCallId: process.toolCallId }),
          })),
        }
      : { read: false, reason: tree.reason },
  };
}

export function stallNoticeMessage(record: StallEvidenceRecord): string {
  const open = Math.round(record.openMs / 1_000);
  const allowed = Math.round(record.allowedMs / 1_000);
  const who =
    record.role === undefined || record.issue === undefined
      ? "This session"
      : `The ${record.role} of ${record.issue}`;
  const allowance =
    record.rule.kind === "deadline"
      ? "its own deadline and the grace allow"
      : "its role's bound allows";
  const tree = record.tree.read
    ? `${record.tree.processes.length} process${record.tree.processes.length === 1 ? "" : "es"} in its tree`
    : `a process tree it could not read (${record.tree.reason})`;
  return (
    `${who} has a \`${record.tool}\` call that has not returned: it has been running ${open} ` +
    `seconds, past the ${allowed} seconds ${allowance}. Its arguments: ${record.arguments}. ` +
    `The stall evidence names ${tree}. The whole record is in the message payload and in ` +
    "the worker's transcript."
  );
}

export type StallNotice =
  | { readonly kind: "topic"; readonly topic: string }
  | { readonly kind: "none"; readonly why: string };

export interface StallNoticeInput {
  readonly session: LegionSessionKind;
  readonly claim: ClaimCapability | undefined;
  readonly project: string | undefined;
  readonly owner: string | undefined;
}

export function stallNoticeTopic(input: StallNoticeInput): StallNotice {
  const { session, claim, project } = input;
  if (session.kind === "controller") {
    return {
      kind: "none",
      why: "the controller's own session is the owner, so its evidence is its transcript and its log",
    };
  }
  if (session.kind === "not-legion")
    return { kind: "none", why: "this session is not a Legion role" };
  if (project === undefined || !isLegionProjectToken(project)) {
    return {
      kind: "none",
      why: `LEGION_PROJECT is not a Legion project token (${project ?? "unset"})`,
    };
  }
  if (claim === undefined) return { kind: "none", why: "this session holds no claim yet" };
  if (session.kind === "root-architect") {
    return { kind: "none", why: "the root architect holds its own role" };
  }
  const own = roleToken(project, claim.issue, claim.role);
  const treeArchitect = roleToken(project, claim.tree, "architect");
  const token = input.owner !== undefined && input.owner !== own ? input.owner : treeArchitect;
  if (token === own) {
    return {
      kind: "none",
      why: "this session holds the only architect role its notice could reach",
    };
  }
  return { kind: "topic", topic: roleTopic(token) };
}

export type StallPublisherEnvoy =
  | { readonly enabled: false }
  | (Pick<EnabledEnvoySettings, "enabled" | "url"> &
      Partial<Pick<EnabledEnvoySettings, "credential">>);

export function createStallPublisher(deps: {
  readonly loadSettings: () => Promise<StallPublisherEnvoy>;
  readonly fetch?: EnvoyFetch;
}): (beforeSend: () => void) => Promise<EnvoyPublish | undefined> {
  const fetchImpl = deps.fetch ?? fetch;
  return async (beforeSend: () => void): Promise<EnvoyPublish | undefined> => {
    const envoy = await deps.loadSettings();
    if (!envoy.enabled) return undefined;
    return createEnvoyClient({
      baseUrl: envoy.url,
      credential: envoy.credential,
      retry: false,
      fetch: (input, init) => {
        beforeSend();
        return fetchImpl(input, init);
      },
    }).publish;
  };
}

const RESEND_FIRST_WAIT_MS = 1_000;
const RESEND_LONGEST_WAIT_MS = 60_000;

function resendWaitMs(attempt: number): number {
  return Math.min(RESEND_FIRST_WAIT_MS * 2 ** (attempt - 1), RESEND_LONGEST_WAIT_MS);
}

const RESEND_CAP_MS = 240_000;

function unheldSleep(ms: number): Promise<void> {
  return delay(ms, undefined, { ref: false });
}

const CALL_ENDED = "legion: the stall notice is not sent again, because its tool call has ended";

function rateLimitedWaitMs(answer: EnvoyApiError | undefined, now: number): number | undefined {
  if (answer === undefined || answer.bodyReadFailed) return undefined;
  if (answer.details.status !== 429 || answer.reason !== "sender_rate_limited") return undefined;
  if (answer.retryAfterSeconds === undefined) return undefined;
  return answer.retryAfterMs(now);
}

type NoticeFailure =
  | { readonly kind: "rate-limited"; readonly waitMs: number; readonly error: string }
  | { readonly kind: "failed"; readonly minWaitMs?: number; readonly error: string };

type NoticeAttempt = { readonly kind: "stored" } | { readonly kind: "untold" } | NoticeFailure;

type NoticeSend = () => ReturnType<EnvoyPublish>;

interface NoticeStop {
  readonly reason: "cap" | "obsolete" | "claim-gone";
  readonly level: "info" | "warn";
  readonly message: string;
  readonly context: Record<string, unknown>;
}

function noticeStop(
  key: string,
  sentForMs: number,
  againInMs = 0,
  stale?: string,
  claimGone?: string
): NoticeStop | undefined {
  if (sentForMs + againInMs > RESEND_CAP_MS) {
    return {
      reason: "cap",
      level: "warn",
      message: "legion: the stall notice is not sent again, because its re-sends reached their cap",
      context: { key, sentForMs, capMs: RESEND_CAP_MS },
    };
  }
  if (stale !== undefined) {
    return {
      reason: "obsolete",
      level: "info",
      message: stale,
      context: { key },
    };
  }
  if (claimGone !== undefined) {
    return {
      reason: "claim-gone",
      level: "warn",
      message: claimGone,
      context: { key },
    };
  }
  return undefined;
}

interface NoticeSent {
  readonly ownerTold: boolean;
  readonly resend: ((onTold?: () => void) => void) | undefined;
}

const NOTICE_UNTOLD: NoticeSent = { ownerTold: false, resend: undefined };

type NoticeTarget =
  | Extract<StallNotice, { kind: "none" }>
  | (Extract<StallNotice, { kind: "topic" }> & { readonly claim: ClaimCapability });

function sameClaim(one: ClaimCapability, other: ClaimCapability): boolean {
  return (
    one.sessionID === other.sessionID &&
    one.tree === other.tree &&
    one.issue === other.issue &&
    one.role === other.role &&
    one.claimToken === other.claimToken &&
    one.generation === other.generation
  );
}

export interface StallTellerDeps {
  readonly now: () => number;
  readonly session: () => LegionSessionKind;
  readonly claim: () => ClaimCapability | undefined;
  readonly project: string | undefined;
  readonly readOwed: (input: OwedInput, signal: AbortSignal) => Promise<LegionOwed>;
  readonly publisher: (beforeSend: () => void) => Promise<EnvoyPublish | undefined>;
  readonly appendEntry: (customType: string, data: unknown) => void;
  readonly log: StallTellerLog;
  readonly owedBoundMs?: number;
  readonly sleep?: (ms: number) => Promise<void>;
}

export function createStallTeller(deps: StallTellerDeps): StallTeller {
  const sleep = deps.sleep ?? unheldSleep;
  const told = new Map<string, StallTold>();

  const write = (record: StallEvidenceRecord): boolean => {
    try {
      deps.appendEntry(STALL_WATCH_ENTRY, record);
      return true;
    } catch (error) {
      deps.log.warn("legion: the stall watch could not write its record to the transcript", {
        toolCallId: record.toolCallId,
        kind: record.kind,
        error: messageFor(error),
      });
      return false;
    }
  };

  const owningArchitect = async (claim: ClaimCapability): Promise<string | undefined> => {
    try {
      const answer = await readOwedWithin(
        deps.readOwed,
        claim,
        deps.owedBoundMs ?? OWED_READ_BOUND_MS
      );
      return answer.architect;
    } catch (error) {
      deps.log.debug("legion: the daemon did not name the architect that owns this claim", {
        issue: claim.issue,
        error: messageFor(error),
      });
      return undefined;
    }
  };

  const attemptNotice = async (
    send: NoticeSend,
    attempt: number,
    where: Record<string, unknown>,
    stopped: () => NoticeStop | undefined,
    previousError?: string
  ): Promise<NoticeAttempt> => {
    try {
      const answer = await send();
      if ("keyTaken" in answer) {
        deps.log.warn("legion: the owner was not told about this session's stuck tool call", {
          ...where,
          attempt,
          error: `another sender's message (${answer.keyTaken.eventId}) already holds the notice's idempotency key`,
        });
        return { kind: "untold" };
      }
      if (answer.kept === true) {
        deps.log.warn("legion: the listener kept the stall notice; no owner has taken it", {
          ...where,
          attempt,
        });
        return { kind: "untold" };
      }
      return { kind: "stored" };
    } catch (error) {
      const stop = stopped();
      if (stop !== undefined) {
        deps.log[stop.level](stop.message, {
          ...where,
          ...stop.context,
          attempts: attempt - 1,
          ...(previousError === undefined ? {} : { error: previousError }),
        });
        return { kind: "untold" };
      }
      const answer = lastAnswerOf(error);
      const senderRateWaitMs = rateLimitedWaitMs(answer, deps.now());
      if (senderRateWaitMs !== undefined) {
        return { kind: "rate-limited", waitMs: senderRateWaitMs, error: messageFor(error) };
      }
      if (finalRefusal(error) !== undefined) {
        deps.log.warn("legion: the owner was not told about this session's stuck tool call", {
          ...where,
          attempt,
          error: messageFor(error),
        });
        return { kind: "untold" };
      }
      const minWaitMs = answer?.details.status === 429 ? answer.retryAfterMs(deps.now()) : 0;
      return {
        kind: "failed",
        ...(minWaitMs > 0 ? { minWaitMs } : {}),
        error: messageFor(error),
      };
    }
  };

  const resendNotice = async (
    send: NoticeSend,
    where: Record<string, unknown>,
    notice: {
      readonly stop: (againInMs?: number) => NoticeStop | undefined;
      readonly stopped: () => NoticeStop | undefined;
    },
    first: NoticeFailure,
    onTold: (() => void) | undefined
  ): Promise<void> => {
    let failure = first;
    const endIfStopped = (attempts: number, againInMs?: number): boolean => {
      const stop = notice.stop(againInMs);
      if (stop === undefined) return false;
      deps.log[stop.level](stop.message, {
        ...where,
        ...stop.context,
        attempts,
        ...(stop.reason === "cap" ? { error: failure.error } : {}),
      });
      return true;
    };
    for (let failed = 1; ; failed += 1) {
      const againInMs =
        failure.kind === "rate-limited"
          ? failure.waitMs
          : Math.max(resendWaitMs(failed), failure.minWaitMs ?? 0);
      if (endIfStopped(failed, againInMs)) return;
      if (failure.kind === "rate-limited") {
        deps.log.warn(
          "legion: the listener refused the stall notice for this session's send rate; it is sent again after the wait the listener named",
          {
            ...where,
            sends: failed,
            retryAfterSeconds: Math.ceil(failure.waitMs / 1_000),
            error: failure.error,
          }
        );
      } else {
        deps.log.warn("legion: the stall notice was not stored, so it is sent again", {
          ...where,
          attempt: failed,
          againInMs,
          error: failure.error,
        });
      }
      await sleep(againInMs);
      if (endIfStopped(failed)) return;
      const next = await attemptNotice(send, failed + 1, where, notice.stopped, failure.error);
      if (next.kind === "stored") {
        onTold?.();
        if (failure.kind === "rate-limited") {
          deps.log.warn("legion: the stall notice was sent again and its owner was told", {
            ...where,
            sends: failed + 1,
          });
        } else {
          deps.log.info("legion: the owner was told late about this session's stuck tool call", {
            ...where,
            attempt: failed + 1,
          });
        }
        return;
      }
      if (next.kind === "untold") return;
      failure = next;
    }
  };

  const publishNotice = async (
    notice: NoticeTarget,
    input: {
      readonly message: string;
      readonly payload: string;
      readonly key: string;
    },
    context: Record<string, unknown>,
    stillOpen: () => boolean
  ): Promise<NoticeSent> => {
    if (notice.kind !== "topic") {
      deps.log.warn("legion: nobody was told about this session's stuck tool call", {
        ...context,
        why: notice.why,
      });
      return NOTICE_UNTOLD;
    }
    const claimGone = (): string | undefined => {
      const claim = deps.claim();
      if (claim === undefined)
        return "legion: this session's claim ended before its owner was told";
      if (!sameClaim(claim, notice.claim)) {
        return "legion: this session's claim changed before its owner was told";
      }
      return undefined;
    };
    const since = deps.now();
    let stop: NoticeStop | undefined;
    const stopped = () => stop;
    const stopDecision = (againInMs?: number): NoticeStop | undefined => {
      const sentForMs = deps.now() - since;
      const cap = noticeStop(input.key, sentForMs, againInMs);
      if (cap !== undefined || againInMs !== undefined) return cap;
      const stale = stillOpen() ? undefined : CALL_ENDED;
      const gone = stale === undefined ? claimGone() : undefined;
      return noticeStop(input.key, sentForMs, 0, stale, gone);
    };
    const beforeSend = (): void => {
      stop = stopDecision();
      if (stop !== undefined) throw new Error(stop.message);
    };
    const publish = await deps.publisher(beforeSend);
    if (!stillOpen()) return NOTICE_UNTOLD;
    if (publish === undefined) {
      deps.log.warn("legion: Envoy is off for this session, so its owner was not told", {
        ...context,
        topic: notice.topic,
      });
      return NOTICE_UNTOLD;
    }
    const gone = claimGone();
    if (gone !== undefined) {
      deps.log.warn(gone, { ...context, topic: notice.topic });
      return NOTICE_UNTOLD;
    }
    const where = { ...context, topic: notice.topic };
    const send = () =>
      publish({
        topic: notice.topic,
        message: input.message,
        payload: input.payload,
        idempotencyKey: input.key,
        sourceSessionID: notice.claim.sessionID,
      });
    const first = await attemptNotice(send, 1, where, stopped);
    if (first.kind === "stored") return { ownerTold: true, resend: undefined };
    if (first.kind === "untold") return NOTICE_UNTOLD;
    return {
      ownerTold: false,
      resend: (onTold) => {
        resendNotice(send, where, { stop: stopDecision, stopped }, first, onTold).catch(
          (error: unknown) => {
            deps.log.warn("legion: the stall notice's re-sends stopped", {
              ...where,
              error: messageFor(error),
            });
          }
        );
      },
    };
  };

  const noticeFor = async (): Promise<NoticeTarget> => {
    const session = deps.session();
    const claim = deps.claim();
    const owner =
      session.kind === "phase-worker" && claim !== undefined
        ? await owningArchitect(claim)
        : undefined;
    let notice: StallNotice;
    try {
      notice = stallNoticeTopic({
        session,
        claim,
        project: deps.project,
        owner,
      });
    } catch (error) {
      return {
        kind: "none",
        why: `this session's role topic could not be built: ${messageFor(error)}`,
      };
    }
    if (notice.kind === "none") return notice;
    if (claim === undefined) return { kind: "none", why: "this session holds no claim yet" };
    return { ...notice, claim };
  };

  return {
    tellOverdue: async (evidence, stillOpen = () => true): Promise<StallTold> => {
      const { toolCallId } = evidence.call;
      const already = told.get(toolCallId);
      if (already !== undefined) {
        deps.log.debug("legion: this stuck call's owner has already been told", { toolCallId });
        return already;
      }
      const record = stallEvidenceRecord(evidence, deps.now(), {
        session: deps.session(),
        claim: deps.claim(),
      });
      const evidenceWritten = write(record);
      deps.log.warn("legion: a tool call of this session has not returned", {
        toolCallId,
        tool: record.tool,
        openMs: record.openMs,
        allowedMs: record.allowedMs,
        arguments: record.arguments,
        tree: record.tree.read ? record.tree.processes.length : record.tree.reason,
      });
      const sent = await publishNotice(
        await noticeFor(),
        {
          message: stallNoticeMessage(record),
          payload: JSON.stringify(record),
          key: `legion-stall:${toolCallId}`,
        },
        { toolCallId, tool: record.tool },
        stillOpen
      );
      const answer = { evidenceWritten, ownerTold: sent.ownerTold };
      told.set(toolCallId, answer);
      sent.resend?.(() => told.set(toolCallId, { evidenceWritten, ownerTold: true }));
      return answer;
    },
  };
}
