import { createHash } from "node:crypto";
import {
  closeSync,
  existsSync,
  openSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  realpathSync,
  writeSync,
} from "node:fs";
import { join } from "node:path";
import type {
  Request as BrowserRequest,
  Response as BrowserResponse,
  ConsoleMessage,
  Page,
} from "../../../packages/dispatch/node_modules/@playwright/test";
import { sessionDirectory } from "../../../packages/envoy-client/src/dispatch-session-directory";
import { handledAttemptKey } from "../../../packages/pi-shared/src/dispatch-user-turn";
import { completeLines } from "../../../packages/test-fixtures/src/transcript-lines";
import { span, until as waitFor } from "../../../packages/test-fixtures/src/wait";

export interface OwnedProcess {
  pid: number;
  start: string;
}

export interface SessionProcess extends OwnedProcess {
  argv: string[];
  env: Record<string, string>;
  cwd: string;
}

/** The start of the process `pid`, field 22 of /proc/<pid>/stat: clock ticks since boot, which the
 *  kernel sets once, at the fork, so a pid and its start name one process even once the kernel
 *  has given the pid to another. Undefined for a process that has ended, a zombie included. */
export function processStart(pid: number): string | undefined {
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    const fields = stat.slice(stat.lastIndexOf(") ") + 2).split(" ");
    return fields[0] === "Z" ? undefined : fields[19];
  } catch {
    return undefined;
  }
}

/** Whether `owned` is still the process it was recorded as: its pid, with the same start. */
export function alive(owned: OwnedProcess): boolean {
  return processStart(owned.pid) === owned.start;
}

/**
 * The stack's session process `owned` as a replacement starts from it: its arguments, environment
 * and working directory, read while it is still that process (`alive`). Only this rig's real
 * processes are captured: an Oh My Pi whose arguments name `--session-dir` and the stack's Oh My
 * Pi session directory, or a `legion claude-bridge` whose arguments name the stack's Claude Code
 * MCP configuration; anything else throws. The stack resolves its directory with `pwd -P`, so
 * these comparisons use its real path even when TMPDIR names a symlink. The environment is never
 * logged.
 */
export function sessionProcess(
  owned: OwnedProcess,
  host: "pi" | "cc",
  stack: string
): SessionProcess {
  const { pid, start } = owned;
  if (!Number.isInteger(pid) || pid <= 1 || !/^\d+$/.test(start) || !alive(owned))
    throw new Error(`the recorded ${host} process has ended or changed identity`);
  const argv = readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0").filter(Boolean);
  const directory = realpathSync(stack);
  const belongs =
    host === "pi"
      ? argv.includes("--session-dir") && argv.includes(join(directory, "sessions/pi/sessions"))
      : argv.includes("claude-bridge") &&
        argv.includes(join(directory, "sessions/cc/config/mcp.json"));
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
  return current;
}

export interface Attempt {
  attempt: number;
  state: string;
  accepted_as?: string | null;
  accepted_at?: string | null;
  write_receipt?: string | null;
  written_at?: string | null;
  // When Dispatch itself expired the attempt unconfirmed; cleared by a later host failure, stored
  // reply or native write.
  write_receipt_expired_at?: string | null;
  reply_id?: string | null;
  error?: string | null;
  // When a Stop withdrew the attempt from its session, before the session ran it.
  withdrawn_at?: string | null;
}

export interface Stored {
  id: string;
  author: { kind: string; id: string };
  in_reply_to: string | null;
  body: string;
  deliveries?: Attempt[];
}

// Bun supplies withResolvers; this program targets ES2022, whose lib has no named result type.
export interface Release {
  promise: Promise<void>;
  resolve: () => void;
}

export interface Gate {
  kind: "accept" | "reply";
  // A dropped request is answered 503 at its release and never reaches Dispatch.
  drop: boolean;
  id?: string;
  release: Release;
}

/** How the proxy ends a held answer (`AnswerHold`): `answer` gives the host Dispatch's own
 *  answer, and `fail` a 503 in its place, after Dispatch committed the request. */
export type AnswerRelease = "answer" | "fail";

/** A held answer: the proxy forwards the request, so Dispatch commits it, and holds Dispatch's
 *  answer from the host until `release` resolves. It holds the first such request after it is
 *  armed, beside any armed `Gate`. */
export interface AnswerHold {
  kind: "accept";
  id?: string;
  attempt?: number;
  // When Dispatch's answer came and the hold began, and that answer's status.
  heldAt?: number;
  status?: number;
  release: { promise: Promise<AnswerRelease>; resolve: (how: AnswerRelease) => void };
}

// The live view's row of the person's Send with Dispatch message id `id`. A stored row names the
// message in `data-message-id`; a Send this page sent keeps its local row key there and names the
// message in `data-dispatch-turn` (AgentThread's UserMessage), until the page is opened again.
export function sendRowSelector(id: string): string {
  return `[data-message-id="dispatch:${id}"], [data-dispatch-turn="dispatch:${id}"]`;
}

export interface HttpObservation {
  at: number;
  kind: "accept" | "recover" | "written" | "reply";
  // A dropped request was held, then answered 503 by the proxy and never forwarded. A released
  // answer was held after Dispatch answered (`AnswerHold`), then given to the host: `status` is
  // what the host got.
  phase: "request" | "response" | "dropped" | "released";
  id: string;
  // The attempt a delivery route names; a reply's path names none.
  attempt?: number;
  receipt: string | null;
  status?: number;
  // The code of Dispatch's refusal, on a response that is not 2xx.
  code?: string;
  // The `command_outcome` a reply's request body names, on that request's row; a body that is not
  // JSON, or that names none, leaves it out.
  command_outcome?: string;
}

/** What a host's log says of the recovery steps of one attempt: the file of the line saying that
 *  a recovery pass's step waits behind another action on the attempt (`queued`), and of the line
 *  saying that this step has ended (`ended`). */
export interface RecoveryLines {
  queued?: string;
  ended?: string;
}

/** Which of the two lines `line`, a line of a Claude Code or Codex channel, is for the attempt
 *  `key`: the channel's stderr words (`recoveryQueuedLine` and `recoveryEndedLine` in
 *  packages/claude-envoy/src/user-turn-router.ts), which a log may carry behind a prefix. */
export function channelRecoveryStep(line: string, key: string): keyof RecoveryLines | undefined {
  if (line.includes(`the recovery of attempt ${key} waits behind another action on that attempt`))
    return "queued";
  if (line.includes(`the recovery of attempt ${key} that waited has ended`)) return "ended";
  return undefined;
}

/** The same for a line of Oh My Pi's log: a JSON object whose `attempt` names the attempt
 *  (`nativeWrites`' `queued` in packages/pi-envoy/extensions/envoy.ts). */
function piRecoveryStep(line: string, key: string): keyof RecoveryLines | undefined {
  let row: unknown;
  try {
    row = JSON.parse(line);
  } catch {
    return undefined;
  }
  if (typeof row !== "object" || row === null || !("attempt" in row) || row.attempt !== key)
    return undefined;
  const message = "message" in row ? row.message : undefined;
  if (message === "envoy: a recovery of a person's Send waits behind another action on it")
    return "queued";
  if (message === "envoy: a recovery of a person's Send that waited has ended") return "ended";
  return undefined;
}

// Every host's accept gives up 10 s after it is sent (`ACCEPT_TIMEOUT_MS`,
// `USER_TURN_ACCEPT_TIMEOUT_MS`): a step that holds an accept's answer lets it go within this of
// the hold's start, and what it requires while the answer is held comes by then.
export const ANSWER_HOLD_MS = 7_000;
// How soon after the hold's start a recovery pass's step queued behind it is seen: five of the
// run's 1 s heartbeats, each of which starts a pass.
const QUEUED_POINT_MS = 5_000;
// How soon after the answer's release that step ends.
const STEP_END_MS = 5_000;

export interface RecoverySurface {
  evidence: string;
  dispatch: string;
  page: Page;
  emit: (record: object) => void;
  latest: (id: string) => Promise<Attempt>;
  getThread: (id: string) => Promise<{ message: Stored; replies: Stored[] }>;
  alive: (owned: OwnedProcess) => boolean;
  drained: (session: string) => Promise<boolean>;
}

export function requireCondition(condition: boolean, reason: string): void {
  if (!condition) throw new Error(reason);
}

/** Reads the command outcome Dispatch stored through its command-history API. Delivery attempts
 *  in the thread response carry no command outcome, so a reply body alone cannot prove refusal. */
export async function requireStoredCommandRefusal(
  surface: RecoverySurface,
  session: string,
  id: string
): Promise<void> {
  const answer = await fetch(
    `${surface.dispatch}/api/v1/agents/${encodeURIComponent(session)}/answers?command_outcomes=true`,
    { headers: { "X-Dispatch-User": "live-delivery" } }
  );
  requireCondition(answer.ok, `stored command history read returned ${answer.status}`);
  const history: { items: { kind: string; id: string; command_outcome?: string }[] } =
    await answer.json();
  const commands = history.items.filter((item) => item.kind === "message" && item.id === id);
  requireCondition(
    commands.length === 1 && commands[0]?.command_outcome === "refused",
    `Dispatch did not store the command as refused: ${JSON.stringify(commands)}`
  );
}

export interface HostSetup extends RecoverySurface {
  host: "pi" | "cc";
  stack: string;
  initial: SessionProcess;
  session: string;
  listener: string;
  // `drop` defaults to true for a reply and to false for an accept.
  arm: (kind: Gate["kind"], drop?: boolean) => Gate;
  holdAnswer: (kind: AnswerHold["kind"]) => AnswerHold;
  // Where each Claude Code channel process this driver starts writes its stderr, one file per
  // pid (Claude Code itself keeps none of an MCP server's stderr once it has connected).
  channelStderr: string;
  stopGroup: (owned: OwnedProcess, signal: "SIGTERM" | "SIGKILL") => Promise<void>;
  capture: (owned: OwnedProcess, host: "pi" | "cc") => SessionProcess;
  // The driver owns every long-lived descriptor and process, including replacements.
  launch: (
    initial: SessionProcess,
    argv: string[],
    host: "pi" | "cc"
  ) => { owned: OwnedProcess; input: string; output: string };
}

export interface NativeCounts {
  users: number;
  cards: number;
  kinds: Record<string, number>;
}

export interface HostProof extends HostSetup {
  readonly current: SessionProcess;
  // Whether this driver started the current process, whose host log the run reads.
  readonly launched: boolean;
  transcriptFiles: () => string[];
  lastSeen: () => Promise<number>;
  gone: () => Promise<boolean>;
  start: (resume: boolean) => Promise<void>;
  // Stops the current process, if it lives, and starts a new session in a process of its own.
  fresh: () => Promise<void>;
  // Stops the current process, if it lives, and resumes the session `id` in a process of its own.
  resume: (id: string) => Promise<void>;
  open: () => Promise<void>;
  send: (body: string) => Promise<string>;
  counts: (token: string) => NativeCounts;
  // What the current process's host log says of the recovery steps of the attempt `key`.
  recoveryLines: (key: string) => RecoveryLines;
  // How many of Oh My Pi's queued inputs (`get_state`'s steering and follow-up queues) name
  // `token`.
  piQueued: (token: string) => Promise<number>;
  // The session's own record that a Stop withdrew the attempt `key`, once it is on disk: the
  // Claude turn-state file's `withdrawn` entry, or Oh My Pi's private native-write receipt in
  // the `withdrawn` state.
  withdrawalRecord: (key: string) => { file: string; record: unknown } | undefined;
  requireUnwrittenRefusal: (
    id: string,
    token: string
  ) => Promise<NativeCounts & { receipt: Attempt }>;
  once: (id: string, token: string) => Promise<void>;
  expire: (id: string) => Promise<void>;
  stop: (signal: "SIGTERM" | "SIGKILL") => Promise<void>;
}

export function hostProof(setup: HostSetup): HostProof {
  const { host, stack, initial, evidence, dispatch, page, emit, latest, drained } = setup;
  let current = initial;
  const home = join(stack, "sessions", host);
  let input = join(home, "stdin");
  // The RPC log of the process this driver started last; the stack's first process has none here.
  let rpcOutput: string | undefined;
  let session = setup.session;
  requireCondition(typeof session === "string" && session.length > 0, "missing real session ID");
  const transcriptFiles = (): string[] =>
    host === "pi"
      ? readdirSync(join(home, "sessions"))
          .filter((file) => file.endsWith(".jsonl"))
          .map((file) => join(home, "sessions", file))
      : // Claude Code keeps one directory of transcripts per project; the plugin's private
        // row-identity index of a session is a file beside them (`.<session>.envoy-stream.jsonl`).
        readdirSync(join(home, "config/projects"), { withFileTypes: true })
          .filter((entry) => entry.isDirectory())
          .flatMap(({ name: directory }) =>
            readdirSync(join(home, "config/projects", directory))
              .filter((file) => file.endsWith(".jsonl"))
              .map((file) => join(home, "config/projects", directory, file))
          );
  const rpc = (frame: object) => {
    const descriptor = openSync(input, "w");
    try {
      writeSync(descriptor, `${JSON.stringify(frame)}\n`);
    } finally {
      closeSync(descriptor);
    }
  };
  const rpcFrames = (output: string) =>
    readFileSync(output, "utf8")
      .split("\n")
      .flatMap((line) => {
        try {
          return [JSON.parse(line)];
        } catch {
          return [];
        }
      });
  const registry = async () => {
    const answer = await fetch(`${setup.listener}/v1/registry/${session}`);
    return answer.ok && (await answer.json()).state === "live";
  };
  const lastSeen = async (): Promise<number> => {
    const answer = await fetch(`${setup.listener}/v1/registry/${session}`);
    requireCondition(answer.ok, "the heartbeat registry read failed");
    const row = await answer.json();
    requireCondition(
      row.state === "live" && Number.isFinite(row.last_seen),
      "the heartbeat registry read has no live registration time"
    );
    return row.last_seen;
  };
  const gone = async () => {
    const answer = await fetch(`${setup.listener}/v1/registry/${session}?include=unresponsive`);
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
    const launched = setup.launch(initial, argv, host);
    input = launched.input;
    const { owned, output } = launched;
    rpcOutput = output;
    if (host === "pi") {
      rpc({ type: "get_state", id: "recovery-state" });
      await waitFor("the resumed Oh My Pi RPC state", () => {
        const answer = rpcFrames(output).find(
          (row) => row.type === "response" && row.id === "recovery-state"
        );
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
        // Pi persists no empty session. Finish a distinct native turn before any tested Send.
        const bootstrap = `recovery-bootstrap-${crypto.randomUUID()}`;
        rpc({ type: "prompt", id: bootstrap, message: `${bootstrap}. Reply ok.` });
        await waitFor("the fresh Oh My Pi bootstrap to finish and persist", () => {
          if (!setup.alive(owned))
            throw new Error("Oh My Pi exited during the fresh-session bootstrap");
          const rows = rpcFrames(output);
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
      rpc({ type: "prompt", id: `recovery-start-${owned.pid}`, message: "Reply ok." });
    }
    await waitFor("the actual session to register live", registry);
    current = setup.capture(owned, host);
    requireCondition(setup.alive(current), "resumed process exited before registration");
    emit({ kind: "process-started", host, session, pid: current.pid, resume });
  };
  const fresh = async () => {
    if (setup.alive(current)) await setup.stopGroup(current, "SIGTERM");
    await start(false);
  };
  const resume = async (id: string) => {
    if (setup.alive(current)) await setup.stopGroup(current, "SIGTERM");
    session = id;
    await start(true);
  };
  const open = async () => {
    await page.goto(`${dispatch}/agents/${session}/live`);
    await page.getByRole("combobox", { name: "Delivery mode" }).selectOption("steer");
    await page.getByTestId("agent-composer").waitFor();
  };
  const send = (body: string) => sendFromBrowser(setup, host, session, body);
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
    return { users: kinds.user ?? 0, cards: kinds.card ?? 0, kinds };
  };
  const recoveryLines = (key: string): RecoveryLines => {
    // Each Claude Code channel's stderr file (`channelStderr`), or the current Oh My Pi process's
    // log, `omp.<date>.<pid>.log` under its home's `.omp/logs`.
    const directory =
      host === "cc" ? setup.channelStderr : join(current.env.HOME ?? "", ".omp", "logs");
    const files = existsSync(directory)
      ? readdirSync(directory)
          .filter((name) => host === "cc" || name.endsWith(`.${current.pid}.log`))
          .map((name) => join(directory, name))
      : [];
    const said: RecoveryLines = {};
    for (const file of files)
      for (const line of completeLines(readFileSync(file, "utf8"))) {
        const step = host === "cc" ? channelRecoveryStep(line, key) : piRecoveryStep(line, key);
        if (step !== undefined) said[step] ??= file;
      }
    return said;
  };
  const piQueued = async (token: string): Promise<number> => {
    const output = rpcOutput;
    if (host !== "pi" || output === undefined)
      throw new Error("only an Oh My Pi process this driver started answers get_state here");
    const id = `recovery-queued-${crypto.randomUUID()}`;
    rpc({ type: "get_state", id });
    const answer = await waitFor("Oh My Pi's state with its queued inputs", () => {
      requireCondition(setup.alive(current), "Oh My Pi exited before it answered get_state");
      return rpcFrames(output).find((row) => row.type === "response" && row.id === id);
    });
    requireCondition(answer.success === true, "Oh My Pi refused get_state");
    const queued = answer.data?.queuedMessages ?? {};
    return [...(queued.steering ?? []), ...(queued.followUp ?? [])].filter(
      (body: unknown) => typeof body === "string" && body.includes(token)
    ).length;
  };
  const withdrawalRecord = (key: string): { file: string; record: unknown } | undefined => {
    if (host === "cc") {
      // The channel's state directory, which the session's MCP configuration names.
      const mcp = JSON.parse(readFileSync(join(home, "config/mcp.json"), "utf8"));
      const file = join(
        mcp.mcpServers.legion.env.CLAUDE_PLUGIN_DATA,
        "turns",
        `${encodeURIComponent(session)}.json`
      );
      if (!existsSync(file)) return undefined;
      const withdrawn: unknown[] = JSON.parse(readFileSync(file, "utf8")).withdrawn ?? [];
      const record = withdrawn.find((entry) => Array.isArray(entry) && entry[0] === key);
      return record === undefined ? undefined : { file, record };
    }
    // The process's own state root (`sessionDirectory`), which defaults under its home.
    const { env } = current;
    const directory = sessionDirectory(
      { ...env, XDG_STATE_HOME: env.XDG_STATE_HOME || join(env.HOME ?? "", ".local", "state") },
      session
    );
    const file = join(
      directory,
      "native-write-receipts",
      createHash("sha256").update(key).digest("hex")
    );
    if (!existsSync(file)) return undefined;
    const record = JSON.parse(readFileSync(file, "utf8"));
    return record.state === "withdrawn" ? { file, record } : undefined;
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
    await requireDelivered(
      page,
      token,
      "one visible native Send that the live view shows as delivered"
    );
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
    await waitFor(
      "Dispatch's persisted unconfirmed outcome",
      async () => (await latest(id)).write_receipt === "unconfirmed"
    );
    await page
      .locator(sendRowSelector(id))
      .getByTestId("agent-delivery-notice")
      .filter({ hasText: /Not delivered:.*may still arrive if the session resumes/s })
      .waitFor();
    requireCondition(
      await page.getByTestId("agent-composer").locator("textarea").isEditable(),
      "expiry suppressed the new-message composer"
    );
    await page.screenshot({ path: join(evidence, "screenshots", `${host}-${id}-deadline.png`) });
    emit({ kind: "deadline-outcome", host, id, receipt: await latest(id) });
  };
  return {
    ...setup,
    get current() {
      return current;
    },
    get session() {
      return session;
    },
    get launched() {
      return current.pid !== initial.pid || current.start !== initial.start;
    },
    transcriptFiles,
    lastSeen,
    gone,
    start,
    fresh,
    resume,
    open,
    send,
    counts,
    recoveryLines,
    piQueued,
    withdrawalRecord,
    requireUnwrittenRefusal,
    once,
    expire,
    stop: (signal: "SIGTERM" | "SIGKILL") => setup.stopGroup(current, signal),
  };
}

export async function sendFromBrowser(
  surface: RecoverySurface,
  host: string,
  session: string,
  body: string
): Promise<string> {
  const { page } = surface;
  const composer = page.getByTestId("agent-composer");
  const textarea = composer.locator("textarea");
  const send = composer.getByRole("button", { name: "Send", exact: true });
  const path = `/api/v1/agents/${session}/messages`;
  const isMessagePost = (request: BrowserRequest) =>
    request.method() === "POST" && new URL(request.url()).pathname === path;
  // What the page does during this step, kept for a Send whose click or response wait fails.
  let postRequests = 0;
  const postFailures: string[] = [];
  const responseStatuses: number[] = [];
  const consoleMessages: { type: string; text: string }[] = [];
  const pageErrors: string[] = [];
  const requested = (request: BrowserRequest) => {
    if (isMessagePost(request)) postRequests++;
  };
  const requestFailed = (request: BrowserRequest) => {
    if (isMessagePost(request)) postFailures.push(request.failure()?.errorText ?? "unknown");
  };
  const responded = (response: BrowserResponse) => {
    if (isMessagePost(response.request())) responseStatuses.push(response.status());
  };
  const logged = (message: ConsoleMessage) => {
    consoleMessages.push({ type: message.type(), text: message.text() });
  };
  const pageError = (error: Error) => {
    pageErrors.push(error.message);
  };
  page.on("request", requested);
  page.on("requestfailed", requestFailed);
  page.on("response", responded);
  page.on("console", logged);
  page.on("pageerror", pageError);
  try {
    await textarea.fill(body);
    // Both settle before either is judged, so a failed step reports the click's own outcome
    // beside the wait's.
    const [waited, clicked] = await Promise.allSettled([
      page.waitForResponse((answer) => isMessagePost(answer.request())),
      send.click(),
    ]);
    if (waited.status === "rejected" || clicked.status === "rejected") {
      const click = clicked.status === "rejected" ? String(clicked.reason) : "succeeded";
      const responseWait = waited.status === "rejected" ? String(waited.reason) : "succeeded";
      // The composer as the failure left it. Each element is counted first: a Playwright read of
      // an element that is there answers at once, and one of a missing element waits out a whole
      // action timeout.
      const state: Record<string, unknown> = {};
      try {
        const buttons = await send.count();
        state.sendButton =
          buttons === 1
            ? { visible: await send.isVisible(), enabled: await send.isEnabled() }
            : { count: buttons };
        const areas = await textarea.count();
        // Whether the composer still holds the Send's text, and its length, never the text:
        // each record is printed.
        const value = areas === 1 ? await textarea.inputValue() : undefined;
        state.textarea =
          value === undefined
            ? { count: areas }
            : { matchesBody: value === body, length: value.length };
      } catch (error) {
        state.stateError = String(error);
      }
      const screenshot = join(
        surface.evidence,
        "screenshots",
        `${host}-${session}-send-failed.png`
      );
      const screenshotError = await page.screenshot({ path: screenshot }).then(
        () => null,
        (error: unknown) => String(error)
      );
      surface.emit({
        kind: "browser-send-failed",
        host,
        session,
        path,
        click,
        responseWait,
        postRequests,
        postFailures,
        responseStatuses,
        consoleMessages,
        pageErrors,
        ...state,
        screenshot,
        screenshotError,
      });
      throw new Error(
        `the browser Send of ${host} session ${session} failed (record browser-send-failed): ` +
          `click ${click}; wait for the POST's response ${responseWait}`
      );
    }
    const response = waited.value;
    requireCondition(response.ok(), `browser Send returned ${response.status()}`);
    const { id } = await response.json();
    surface.emit({ kind: "send", host, session, id });
    return id;
  } finally {
    page.off("request", requested);
    page.off("requestfailed", requestFailed);
    page.off("response", responded);
    page.off("console", logged);
    page.off("pageerror", pageError);
  }
}

/**
 * Waits, as `what`, until the live view shows the person the Send with `token` once, as
 * delivered. It draws a Send its session's own stream carries as that conversation row, with no
 * notice, and a Send the stream does not carry as the stored message with its receipt's notice
 * ("Delivered to the session's conversation."). Either way, no Waiting, Not delivered or Failed
 * notice may remain.
 */
export async function requireDelivered(page: Page, token: string, what: string): Promise<void> {
  await waitFor(what, async () => {
    const row = page.getByTestId("agent-message-user").filter({ hasText: token });
    return (
      (await row.count()) === 1 &&
      (await row.getByText(/Not delivered:|Failed:|Waiting for the session to confirm/).count()) ===
        0
    );
  });
}

/** A scenario's open-accept-recovery step (`openAcceptRecovery`): its Send, the held answer of its
 *  accept, and where the host says what its recovery passes do. */
export interface OpenAcceptStep {
  surface: Pick<RecoverySurface, "emit">;
  wire: readonly HttpObservation[];
  heartbeatMs: number;
  host: string;
  scenario: string;
  id: string;
  hold: AnswerHold;
  // What the host's log says so far of the recovery steps of the attempt `key`.
  lines: (key: string) => RecoveryLines | Promise<RecoveryLines>;
  // The Send's user rows and cards in the session so far.
  reached: () => { users: number; cards: number } | Promise<{ users: number; cards: number }>;
  // Throws once the session's process has ended, so that no wait outlives it.
  sound: () => void;
  // Whether a recovery pass of this host steps on an attempt whose accept is open. Oh My Pi's
  // does not: its pass recovers only a receipt waiting for recovery to prove its native write
  // (`recoverNative`; `NativeWriteReceipts.flush` and `send` in
  // packages/pi-envoy/src/native-write-receipts.ts), which `restore` sets only for a `reserved`
  // receipt beside a native row of its message, and `acceptForHandoff`
  // (packages/pi-envoy/extensions/envoy.ts) persists the `accepted` record before the turn
  // reaches Oh My Pi, so no native row stands beside a `reserved` receipt.
  meets: boolean;
}

/**
 * The open-accept-recovery step: a frame's open accept and a recovery pass of the same process
 * meet on every run. The proxy holds the answer of the Send's accept, which Dispatch has committed
 * (`hold`). Within `QUEUED_POINT_MS` of the hold's start, the step waits for a recovery pass's step
 * for the attempt that waits behind the accept, and never for that step to run: the host's line
 * saying so, or, at a build with no owner of the attempt, the proxy's record of a `/recover` of
 * the attempt answered 200. Then it lets the answer go and waits, within `STEP_END_MS`, for that
 * step's end: the host's line saying so, or, at a build with no owner, the refusal post that ends
 * the handling of that `/recover`'s answer, when it posts one. Where no pass can meet the accept
 * (`meets`), it holds the answer for three heartbeats and requires that no line and no `/recover`
 * touched the attempt meanwhile. It records the hold, the point seen, the attempt's `/recover`
 * requests while the answer was held and every refusal post of the Send
 * (`open-accept-recovery`). It then requires one refusal post, two heartbeats after the first,
 * and at most one user row and no card of the Send.
 */
export async function openAcceptRecovery(step: OpenAcceptStep): Promise<void> {
  const { wire, hold, id, heartbeatMs } = step;
  const heldAt = await waitFor("the held answer of the Send's accept", () => {
    step.sound();
    return hold.heldAt;
  });
  const { attempt } = hold;
  if (hold.id !== id || attempt === undefined)
    throw new Error(`the proxy held the answer of ${hold.id}'s accept, not of ${id}'s`);
  const key = handledAttemptKey(id, attempt);
  const recovers = () =>
    wire.filter((row) => row.kind === "recover" && row.id === id && row.attempt === attempt);
  let point: { seen: "queued-line" | "recover-200" | "none"; at: number; where?: string };
  if (step.meets) {
    point = await waitFor(`a recovery pass's step for ${key} behind its held accept`, async () => {
      step.sound();
      const said = (await step.lines(key)).queued;
      if (said !== undefined) return { seen: "queued-line" as const, at: Date.now(), where: said };
      const answered = recovers().find(
        (row) => row.phase === "response" && row.status === 200 && row.at >= heldAt
      );
      if (answered !== undefined) return { seen: "recover-200" as const, at: answered.at };
      requireCondition(
        Date.now() - heldAt <= QUEUED_POINT_MS,
        `no recovery pass met the held accept of ${key} within ${QUEUED_POINT_MS} ms: no line ` +
          "said a pass's step waits behind it and no /recover of it was answered 200, and a run " +
          "that misses the race is no evidence"
      );
      return undefined;
    });
  } else {
    await span(
      3 * heartbeatMs,
      "three heartbeats, each of which starts a recovery pass, while the accept's answer is held: " +
        "a pass that leaves the attempt alone leaves no event to wait for"
    );
    const said = await step.lines(key);
    const asked = recovers().filter((row) => row.at >= heldAt);
    requireCondition(
      said.queued === undefined && asked.length === 0,
      `a recovery pass touched ${key} while its accept's answer was held: ${JSON.stringify({ said, asked })}`
    );
    point = { seen: "none", at: Date.now() };
  }
  const releasedAt = Date.now();
  hold.release.resolve("answer");
  let ended: { seen: "ended-line" | "refusal-after-recover" | "none"; at: number; where?: string } =
    { seen: "none", at: releasedAt };
  if (point.seen === "queued-line") {
    ended = await waitFor(`the end of the queued recovery step of ${key}`, async () => {
      step.sound();
      const said = (await step.lines(key)).ended;
      if (said !== undefined) return { seen: "ended-line" as const, at: Date.now(), where: said };
      requireCondition(
        Date.now() - releasedAt <= STEP_END_MS,
        `the queued recovery step of ${key} did not end within ${STEP_END_MS} ms of its accept's answer`
      );
      return undefined;
    });
  } else if (point.seen === "recover-200") {
    const since = point.at;
    ended = await waitFor(`the end of the handling of ${key}'s /recover answer`, () => {
      step.sound();
      const post = wire.find(
        (row) => row.kind === "reply" && row.id === id && row.phase === "request" && row.at >= since
      );
      if (post !== undefined) return { seen: "refusal-after-recover" as const, at: post.at };
      return Date.now() - releasedAt > STEP_END_MS
        ? { seen: "none" as const, at: Date.now() }
        : undefined;
    });
  }
  const posts = () => wire.filter((row) => row.kind === "reply" && row.id === id);
  await waitFor(`the refusal post of ${id}`, () => {
    step.sound();
    return posts().some((row) => row.phase === "request");
  });
  await span(
    2 * heartbeatMs,
    "a second refusal post, of the frame or of a recovery pass, comes at once after the first: " +
      "one that never comes leaves no event to wait for"
  );
  const refusals = posts();
  const posted = refusals.filter((row) => row.phase === "request").length;
  const reached = await step.reached();
  step.surface.emit({
    kind: "open-accept-recovery",
    host: step.host,
    scenario: step.scenario,
    id,
    attempt,
    hold: { heldAt, releasedAt, heldMs: releasedAt - heldAt, dispatchStatus: hold.status },
    point: { ...point, afterHoldMs: point.at - heldAt },
    ended,
    recoversWhileHeld: recovers()
      .filter((row) => row.at >= heldAt && row.at <= releasedAt)
      .map(({ at, phase, status, code }) => ({ at, phase, status, code })),
    refusalPosts: refusals.map(({ at, phase, status, code }) => ({ at, phase, status, code })),
    reached,
  });
  requireCondition(
    posted === 1,
    `the refusal of ${key} was posted ${posted} times, not once: ${JSON.stringify(refusals.map(({ phase, status }) => ({ phase, status })))}`
  );
  requireCondition(
    reached.users <= 1 && reached.cards === 0,
    `the Send reached the session as ${reached.users} user rows and ${reached.cards} cards`
  );
}

// The death and resume windows of `recoveryWindows`, in the order it runs them.
export const RECOVERY_WINDOWS = [
  "accept-never",
  "accept-dropped",
  "slash-never",
  "before-bound",
  "after-bound",
] as const;
export type RecoveryWindow = (typeof RECOVERY_WINDOWS)[number];

export async function recoveryWindows(
  proof: HostProof,
  wire: readonly HttpObservation[],
  heartbeatMs: number,
  scenarios: readonly RecoveryWindow[] = RECOVERY_WINDOWS
): Promise<void> {
  const { host, page, emit, latest } = proof;
  // The session the host's own scenarios ran on, whose process they leave ended. `accept-dropped`
  // resumes it rather than start a new one, so that its Send reaches a session that already holds
  // the state those scenarios' Sends left in the host and its plugin.
  const earlier = proof.session;
  for (const scenario of scenarios) {
    if (scenario === "accept-dropped") await proof.resume(earlier);
    // The open-accept-recovery step reads the host's log; a Claude Code channel's stderr reaches
    // the run only from a process this driver started (`channelStderr`).
    else if (!proof.alive(proof.current) || (scenario === "slash-never" && !proof.launched))
      await proof.fresh();
    await proof.open();
    const token = `recovery-${crypto.randomUUID()}`;
    // Unknown Pi slash text is a prompt; /record has only a terminal handler at the host pin.
    let body = `${token}. Reply ok.`;
    if (scenario === "slash-never") body = host === "pi" ? "/record" : `/unknown-${token}`;
    const held =
      scenario === "slash-never"
        ? proof.arm("reply")
        : proof.arm("accept", scenario === "accept-dropped");
    const accept = scenario === "slash-never" ? proof.holdAnswer("accept") : undefined;
    const id = await proof.send(body);
    const sentAt = Date.now();
    const refusedToken = host === "pi" ? id : token;
    if (accept !== undefined)
      await openAcceptRecovery({
        surface: proof,
        wire,
        heartbeatMs,
        host,
        scenario,
        id,
        hold: accept,
        lines: proof.recoveryLines,
        reached: () => proof.counts(refusedToken),
        sound: () =>
          requireCondition(
            proof.alive(proof.current),
            `the ${host} process ${proof.current.pid} exited during the open-accept-recovery step`
          ),
        meets: host === "cc",
      });
    await waitFor("the actual accept or refusal HTTP request", () => held.id === id);
    if (scenario === "slash-never") await proof.requireUnwrittenRefusal(id, refusedToken);
    await proof.stop(scenario === "slash-never" ? "SIGKILL" : "SIGTERM");
    held.release.resolve();
    if (scenario !== "accept-dropped")
      await waitFor(
        "the held acceptance to commit after process death",
        async () => (await latest(id)).accepted_as === "user_turn"
      );
    if (scenario === "slash-never")
      emit({
        kind: "slash-refusal-unwritten",
        host,
        id,
        ...(await proof.requireUnwrittenRefusal(id, refusedToken)),
      });
    // The fields this scenario adds to its scenario-complete record.
    let outcome: Record<string, unknown> = {};
    if (scenario === "accept-dropped") {
      const dropped = await waitFor("the proxy to answer the held accept unforwarded", () =>
        wire.find((row) => row.id === id && row.kind === "accept" && row.phase === "dropped")
      );
      const unaccepted = await latest(id);
      requireCondition(
        !unaccepted.accepted_as && !unaccepted.accepted_at,
        "the dropped accept reached Dispatch: the attempt holds an acceptance"
      );
      // The stopped process had ended before the proxy dropped its accept, so each row after the
      // drop is the resumed process's.
      const dropIndex = wire.indexOf(dropped);
      const isRecover = (row: HttpObservation) =>
        row.id === id && row.kind === "recover" && row.phase === "request";
      await proof.start(true);
      const first = await waitFor("the resumed process's first accept and its answer", () => {
        const accepts = wire
          .slice(dropIndex + 1)
          .filter((row) => row.id === id && row.kind === "accept");
        const request = accepts.find((row) => row.phase === "request");
        const answer = accepts.find((row) => row.phase === "response");
        return request && answer && { request, answer };
      });
      const acceptDelayMs = first.request.at - sentAt;
      requireCondition(
        first.answer.code !== "ACCEPT_STALE",
        `Dispatch refused the first accept after the resume ACCEPT_STALE, ${acceptDelayMs} ms ` +
          "after the Send: an attempt more than a minute old takes no accept, and this proof " +
          "needs a prompt resume, so the run is at fault and proves nothing"
      );
      await proof.once(id, token);
      const settled = wire.slice(dropIndex + 1).filter(isRecover).length;
      await span(
        5 * heartbeatMs,
        "a heartbeat's recovery pass that asks Dispatch nothing leaves no event to wait for"
      );
      const total = wire.slice(dropIndex + 1).filter(isRecover).length;
      requireCondition(
        total === settled,
        `the resumed process asked /recover about its written Send again: ${settled} calls ` +
          `before five heartbeats, ${total} after`
      );
      requireCondition(
        total <= 2,
        `the resumed process asked /recover ${total} times, more than once from its recovery ` +
          "pass and once from the redelivered frame"
      );
      outcome = {
        session: proof.session,
        recovers: total,
        stoppedProcessRecovers: wire.slice(0, dropIndex).filter(isRecover).length,
        accepts: wire.filter((row) => row.id === id && row.kind === "accept"),
        acceptDelayMs,
      };
    } else if (scenario === "before-bound") {
      await page.evaluate((selector) => {
        const state = window as Window & {
          recoveryExpired?: boolean;
          recoveryObserver?: MutationObserver;
        };
        state.recoveryExpired = false;
        state.recoveryObserver = new MutationObserver(() => {
          const row = document.querySelector(selector);
          if (row?.textContent?.includes("Not delivered:")) state.recoveryExpired = true;
        });
        state.recoveryObserver.observe(document.body, {
          childList: true,
          subtree: true,
          characterData: true,
        });
      }, sendRowSelector(id));
      const failures: unknown[] = [];
      try {
        await proof.start(true);
        await proof.once(id, token);
        const sawExpired = await page.evaluate(
          () => (window as Window & { recoveryExpired?: boolean }).recoveryExpired
        );
        requireCondition(!sawExpired, "resume before the bound showed not-delivered");
      } catch (error) {
        failures.push(error);
      }
      try {
        await page.evaluate(() =>
          (
            window as Window & { recoveryObserver?: MutationObserver }
          ).recoveryObserver?.disconnect()
        );
      } catch (error) {
        failures.push(error);
      }
      if (failures.length === 1) throw failures[0];
      if (failures.length > 1)
        throw new AggregateError(failures, "Resume proof and observer cleanup failed", {
          cause: failures[0],
        });
    } else {
      await proof.expire(id);
      if (scenario === "after-bound") {
        await proof.start(true);
        await proof.once(id, token);
        await waitFor(
          "the late native write to replace the live-view warning",
          async () =>
            (await page
              .locator(sendRowSelector(id))
              .getByText(/Not delivered:/)
              .count()) === 0
        );
      } else if (scenario === "accept-never") {
        const old = proof.session;
        await proof.start(false);
        requireCondition(proof.session !== old, "resend must target a genuinely new session");
        await proof.open();
        const resent = await proof.send(body);
        requireCondition(resent !== id, "a new Send must create a new stored message");
        await proof.once(resent, token);
      }
    }
    emit({ kind: "scenario-complete", host, scenario, id, ...outcome });
    // A never-resumed session stays stopped; later cases start a different session.
    if (proof.alive(proof.current)) await proof.stop("SIGTERM");
  }
}
