import { readdir, readFile } from "node:fs/promises";
import path from "node:path";
import { isLegionProjectToken, type LegionStepRole, roleToken, roleTopic } from "@legion/contracts";
import type { LegionOwed, LegionStallStoppedRequest } from "@legion/contracts/legion-api";
import { messageFor } from "@legion/envoy-client/errors";
import {
  EnvoyApiError,
  type KeyTakenResult,
  type PublishResult,
} from "@legion/envoy-client/transport";
import {
  type OwedInput,
  retryWhileDaemonRestarts,
  routeNotServed,
  withinBudget,
} from "@legion/pi-shared/daemon-client";
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops";
import {
  type EnvoyPublish,
  OWED_READ_BOUND_MS,
  readOwedWithin,
} from "@legion/pi-shared/phase-reminder";
import type {
  StallCall,
  StallEvidence,
  StallProcess,
  StallProcessTree,
  StallRule,
  StallStep,
  StallStop,
  StallTold,
  StallWatchdogLog,
  StallWatchdogTeller,
} from "@legion/pi-shared/stall-watchdog";
import type { z } from "zod";
import type { LegionSessionKind } from "./classify";

const CLOCK_TICKS_PER_SECOND = 100;

export const STALL_READ_ENVIRONMENT = ["PI_TOOL_CALL_ID", "PI_SESSION_FILE"] as const;

export const STALL_DIGEST_LIMIT = 512;

export const STALL_WATCH_ENTRY = "legion-stall-watch";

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
    // Each name once: gVisor's /proc can list a pid twice (google/gvisor#15504).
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
  if (marker.length >= limit) return text.slice(0, limit);
  return text.slice(0, limit - marker.length) + marker;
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

export interface StallStepTranscript {
  readonly kind: "step";
  readonly at: string;
  readonly toolCallId: string;
  readonly tool: string;
  readonly step: StallStep;
  readonly openMs: number;
  readonly outcome: string;
}

export interface StallStoppedTranscript {
  readonly kind: "stopped";
  readonly at: string;
  readonly toolCallId: string;
  readonly tool: string;
  readonly reason: string;
}

export type StallWatchRecord = StallEvidenceRecord | StallStepTranscript | StallStoppedTranscript;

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
    `The worker is recovering it in steps, with ${tree}; the whole record is in this message's ` +
    "payload and in the worker's own transcript."
  );
}

export type StallNotice =
  | { readonly kind: "topic"; readonly topic: string }
  | { readonly kind: "daemon" }
  | { readonly kind: "none"; readonly why: string };

export type StallStoppedReport = Readonly<
  Omit<z.input<typeof LegionStallStoppedRequest>, "grantId">
>;

export interface StallNoticeInput {
  readonly session: LegionSessionKind;
  readonly claim: ClaimCapability | undefined;
  readonly project: string | undefined;
  readonly owner: string | undefined;
  readonly notice: "overdue" | "stopped";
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
    if (input.notice === "overdue") {
      return {
        kind: "none",
        why: "a root architect's session recovers its own call and the daemon relaunches a process its ladder ends, so the daemon is told only once those steps stop short",
      };
    }
    return { kind: "daemon" };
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

export interface StallTellerDeps {
  readonly now: () => number;
  readonly session: () => LegionSessionKind;
  readonly claim: () => ClaimCapability | undefined;
  readonly project: string | undefined;
  readonly readOwed: (input: OwedInput, signal: AbortSignal) => Promise<LegionOwed>;
  readonly publisher: () => Promise<EnvoyPublish | undefined>;
  readonly reportStopped: (claim: ClaimCapability, report: StallStoppedReport) => Promise<void>;
  readonly appendEntry: (customType: string, data: unknown) => void;
  readonly log: StallWatchdogLog;
  readonly owedBoundMs?: number;
  readonly sleep?: (ms: number) => Promise<void>;
}

const STALL_NOTICE_SENDS = 4;

type SendNotice = () => Promise<Pick<PublishResult, "kept"> | KeyTakenResult>;

interface NoticeRateLimited {
  readonly kind: "rate-limited";
  readonly retryAfterSeconds: number;
  readonly error: EnvoyApiError;
}

type NoticeAttempt =
  | { readonly kind: "told" }
  | { readonly kind: "kept" }
  | NoticeRateLimited
  | { readonly kind: "refused"; readonly error: unknown };

interface NoticeSent {
  readonly ownerTold: boolean;
  readonly resend: ((onTold?: () => void) => void) | undefined;
}

const NOTICE_UNTOLD: NoticeSent = { ownerTold: false, resend: undefined };

type NoticeTarget =
  | Extract<StallNotice, { kind: "none" }>
  | (Extract<StallNotice, { kind: "topic" | "daemon" }> & { readonly claim: ClaimCapability });

function sameClaim(one: ClaimCapability, other: ClaimCapability): boolean {
  return (
    one.sessionID === other.sessionID &&
    one.tree === other.tree &&
    one.issue === other.issue &&
    one.role === other.role
  );
}

export function createStallTeller(deps: StallTellerDeps): StallWatchdogTeller {
  const told = new Map<string, StallTold>();
  const stopsTold = new Set<string>();

  const write = (record: StallWatchRecord): boolean => {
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

  const sleep = deps.sleep ?? ((ms: number) => Bun.sleep(ms));

  const attempt = async (send: SendNotice): Promise<NoticeAttempt> => {
    try {
      const answer = await send();
      if ("keyTaken" in answer) {
        return {
          kind: "refused",
          error: new Error(
            `another sender's message (${answer.keyTaken.eventId}) already holds the notice's idempotency key`
          ),
        };
      }
      return answer.kept === true ? { kind: "kept" } : { kind: "told" };
    } catch (error) {
      if (
        error instanceof EnvoyApiError &&
        error.reason === "sender_rate_limited" &&
        error.retryAfterSeconds !== undefined
      ) {
        return { kind: "rate-limited", retryAfterSeconds: error.retryAfterSeconds, error };
      }
      return { kind: "refused", error };
    }
  };

  const logUntold = (
    outcome: Extract<NoticeAttempt, { kind: "kept" | "refused" }>,
    context: Record<string, unknown>
  ): void => {
    if (outcome.kind === "kept") {
      deps.log.warn("legion: the listener kept the stall notice; no owner has taken it", context);
      return;
    }
    deps.log.warn("legion: the owner was not told about this session's stuck tool call", {
      ...context,
      error: messageFor(outcome.error),
    });
  };

  const logWait = (outcome: NoticeRateLimited, context: Record<string, unknown>): void => {
    deps.log.warn(
      "legion: the listener refused the stall notice for this session's send rate; it is sent again after the wait the listener named",
      { ...context, retryAfterSeconds: outcome.retryAfterSeconds, error: messageFor(outcome.error) }
    );
  };

  const resendNotice = async (
    send: SendNotice,
    firstWaitSeconds: number,
    context: Record<string, unknown>,
    onTold: (() => void) | undefined
  ): Promise<void> => {
    let waitSeconds = firstWaitSeconds;
    for (let sends = 2; sends <= STALL_NOTICE_SENDS; sends += 1) {
      const outcome = await attempt(() => sleep(waitSeconds * 1_000).then(send));
      const where = { ...context, sends };
      if (outcome.kind === "told") {
        onTold?.();
        deps.log.warn("legion: the stall notice was sent again and its owner was told", where);
        return;
      }
      if (outcome.kind !== "rate-limited") {
        logUntold(outcome, where);
        return;
      }
      if (sends === STALL_NOTICE_SENDS) {
        deps.log.warn(
          `legion: the listener refused the stall notice for this session's send rate; it was given up after ${STALL_NOTICE_SENDS} sends`,
          { ...where, error: messageFor(outcome.error) }
        );
        return;
      }
      logWait(outcome, where);
      waitSeconds = outcome.retryAfterSeconds;
    }
  };

  const publishNotice = async (
    notice: NoticeTarget,
    input: { readonly message: string; readonly payload: string; readonly key: string },
    context: Record<string, unknown>
  ): Promise<NoticeSent> => {
    if (notice.kind !== "topic") {
      deps.log.warn("legion: nobody was told about this session's stuck tool call", {
        ...context,
        why:
          notice.kind === "none" ? notice.why : "only a stopped ladder goes to the daemon's route",
      });
      return NOTICE_UNTOLD;
    }
    const publish = await deps.publisher();
    if (publish === undefined) {
      deps.log.warn("legion: Envoy is off for this session, so its owner was not told", {
        ...context,
        topic: notice.topic,
      });
      return NOTICE_UNTOLD;
    }
    const claim = deps.claim();
    if (claim === undefined || !sameClaim(claim, notice.claim)) {
      deps.log.warn(
        claim === undefined
          ? "legion: this session's claim ended before its owner was told"
          : "legion: this session's claim changed before its owner was told",
        { ...context, topic: notice.topic }
      );
      return NOTICE_UNTOLD;
    }
    const send: SendNotice = () =>
      publish({
        topic: notice.topic,
        message: input.message,
        payload: input.payload,
        idempotencyKey: input.key,
        sourceSessionID: notice.claim.sessionID,
      });
    const where = { ...context, topic: notice.topic };
    const first = await attempt(send);
    if (first.kind === "told") return { ownerTold: true, resend: undefined };
    if (first.kind !== "rate-limited") {
      logUntold(first, where);
      return NOTICE_UNTOLD;
    }
    logWait(first, { ...where, sends: 1 });
    return {
      ownerTold: false,
      resend: (onTold) => {
        void resendNotice(send, first.retryAfterSeconds, where, onTold);
      },
    };
  };

  const noticeFor = async (which: StallNoticeInput["notice"]): Promise<NoticeTarget> => {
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
        notice: which,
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

  const reportToDaemon = async (
    claim: ClaimCapability,
    report: StallStoppedReport,
    untold: () => void
  ): Promise<void> => {
    const context = { toolCallId: report.toolCallId, tool: report.tool, stop: report.stop };
    const sent = retryWhileDaemonRestarts(
      "the stopped stall watch's report",
      () => deps.reportStopped(claim, report),
      { now: deps.now, ...(deps.sleep === undefined ? {} : { sleep: deps.sleep }) }
    ).then(
      () => true,
      (error: unknown) => {
        untold();
        const predatesRoute = routeNotServed(error);
        deps.log.warn(
          "legion: the daemon did not take this session's stopped stall watch, so no alert was raised for it",
          {
            ...context,
            error: messageFor(error),
            ...(predatesRoute
              ? {
                  why: "the daemon predates the stall/stopped route: upgrade the daemon before this plugin, and roll this plugin back before the daemon",
                }
              : {}),
          }
        );
        return false;
      }
    );
    const boundMs = deps.owedBoundMs ?? OWED_READ_BOUND_MS;
    if ((await withinBudget<boolean | "passed">(sent, boundMs, () => "passed")) === "passed") {
      deps.log.warn(
        "legion: the daemon has not yet taken this session's stopped stall watch; its report goes on",
        { ...context, boundMs }
      );
    }
  };

  return {
    tellOverdue: async (evidence: StallEvidence): Promise<StallTold> => {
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
        await noticeFor("overdue"),
        {
          message: stallNoticeMessage(record),
          payload: JSON.stringify(record),
          key: `legion-stall:${toolCallId}`,
        },
        { toolCallId, tool: record.tool }
      );
      const answer = { evidenceWritten, ownerTold: sent.ownerTold };
      told.set(toolCallId, answer);
      sent.resend?.(() => told.set(toolCallId, { evidenceWritten, ownerTold: true }));
      return answer;
    },

    recordStep: ({ call, step, openMs, outcome }) => {
      write({
        kind: "step",
        at: new Date(deps.now()).toISOString(),
        toolCallId: call.toolCallId,
        tool: call.toolName,
        step,
        openMs,
        outcome,
      });
      deps.log.warn("legion: the stall watch carried a stuck tool call one step", {
        toolCallId: call.toolCallId,
        tool: call.toolName,
        step,
        openMs,
        outcome,
      });
    },

    tellStopped: async (call: StallCall, stop: StallStop): Promise<void> => {
      const { reason } = stop;
      write({
        kind: "stopped",
        at: new Date(deps.now()).toISOString(),
        toolCallId: call.toolCallId,
        tool: call.toolName,
        reason,
      });
      deps.log.warn("legion: the stall watch stopped short of a step", {
        toolCallId: call.toolCallId,
        tool: call.toolName,
        reason,
      });
      const key = `${call.toolCallId}:${stop.kind}`;
      if (stopsTold.has(key)) return;
      stopsTold.add(key);
      const target = await noticeFor("stopped");
      if (target.kind === "daemon") {
        await reportToDaemon(
          target.claim,
          {
            toolCallId: call.toolCallId,
            tool: call.toolName,
            stop: stop.kind,
            ...(stop.exits === undefined ? {} : { exits: stop.exits }),
          },
          () => stopsTold.delete(key)
        );
        return;
      }
      const claim = deps.claim();
      const who = claim === undefined ? "A session" : `The ${claim.role} of ${claim.issue}`;
      const sent = await publishNotice(
        target,
        {
          message:
            `${who} has a \`${call.toolName}\` call it cannot recover from on its own: ${reason}. ` +
            "The evidence for the call is in that session's transcript.",
          payload: JSON.stringify({ toolCallId: call.toolCallId, tool: call.toolName, reason }),
          key: `legion-stall-stopped:${call.toolCallId}`,
        },
        { toolCallId: call.toolCallId, tool: call.toolName, reason }
      );
      sent.resend?.();
    },
  };
}
