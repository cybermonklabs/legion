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
} from "@playwright/test";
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

export function processStart(pid: number): string | undefined {
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    const fields = stat.slice(stat.lastIndexOf(") ") + 2).split(" ");
    return fields[0] === "Z" ? undefined : fields[19];
  } catch {
    return undefined;
  }
}

export function alive(owned: OwnedProcess): boolean {
  return processStart(owned.pid) === owned.start;
}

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
  handoff?: "pending" | "recorded" | null;
  handed_over_at?: string | null;
  write_receipt_expired_at?: string | null;
  reply_id?: string | null;
  error?: string | null;
  withdrawn_at?: string | null;
}

export interface Stored {
  id: string;
  author: { kind: string; id: string };
  in_reply_to: string | null;
  body: string;
  deliveries?: Attempt[];
}

export interface Release {
  promise: Promise<void>;
  resolve: () => void;
}

export interface Gate {
  kind: "accept" | "reply" | "written" | "handoff";
  drop: boolean;
  only?: string;
  sticky?: boolean;
  id?: string;
  attempt?: number;
  release: Release;
}

export type AnswerRelease = "answer" | "fail";

export interface AnswerHold {
  kind: "accept";
  id?: string;
  attempt?: number;
  heldAt?: number;
  status?: number;
  release: { promise: Promise<AnswerRelease>; resolve: (how: AnswerRelease) => void };
}

export function sendRowSelector(id: string): string {
  return `[data-message-id="dispatch:${id}"], [data-dispatch-turn="dispatch:${id}"]`;
}

export interface HttpObservation {
  at: number;
  kind: "accept" | "recover" | "written" | "reply" | "handoff";
  phase: "request" | "response" | "dropped" | "released";
  id: string;
  attempt?: number;
  receipt: string | null;
  status?: number;
  code?: string;
  command_outcome?: string;
}

export interface RecoveryLines {
  queued?: string;
  ended?: string;
}

export function channelRecoveryStep(line: string, key: string): keyof RecoveryLines | undefined {
  if (line.includes(`the recovery of attempt ${key} waits behind another action on that attempt`))
    return "queued";
  if (line.includes(`the recovery of attempt ${key} that waited has ended`)) return "ended";
  return undefined;
}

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

export const ANSWER_HOLD_MS = 7_000;
const QUEUED_POINT_MS = 5_000;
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
  arm: (kind: Gate["kind"], drop?: boolean, only?: string, sticky?: boolean) => Gate;
  disarm: (gate: Gate) => void;
  holdAnswer: (kind: AnswerHold["kind"]) => AnswerHold;
  channelStderr: string;
  stopGroup: (owned: OwnedProcess, signal: "SIGTERM" | "SIGKILL") => Promise<void>;
  capture: (owned: OwnedProcess, host: "pi" | "cc") => SessionProcess;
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
  readonly launched: boolean;
  transcriptFiles: () => string[];
  lastSeen: () => Promise<number>;
  gone: () => Promise<boolean>;
  start: (resume: boolean) => Promise<void>;
  fresh: () => Promise<void>;
  resume: (id: string) => Promise<void>;
  open: () => Promise<void>;
  send: (body: string) => Promise<string>;
  counts: (token: string) => NativeCounts;
  recoveryLines: (key: string) => RecoveryLines;
  piQueued: (token: string) => Promise<number>;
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
  let rpcOutput: string | undefined;
  let session = setup.session;
  requireCondition(typeof session === "string" && session.length > 0, "missing real session ID");
  const transcriptFiles = (): string[] =>
    host === "pi"
      ? readdirSync(join(home, "sessions"))
          .filter((file) => file.endsWith(".jsonl"))
          .map((file) => join(home, "sessions", file))
      : readdirSync(join(home, "config/projects"), { withFileTypes: true })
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
    const [waited, clicked] = await Promise.allSettled([
      page.waitForResponse((answer) => isMessagePost(answer.request())),
      send.click(),
    ]);
    if (waited.status === "rejected" || clicked.status === "rejected") {
      const click = clicked.status === "rejected" ? String(clicked.reason) : "succeeded";
      const responseWait = waited.status === "rejected" ? String(waited.reason) : "succeeded";
      const state: Record<string, unknown> = {};
      try {
        const buttons = await send.count();
        state.sendButton =
          buttons === 1
            ? { visible: await send.isVisible(), enabled: await send.isEnabled() }
            : { count: buttons };
        const areas = await textarea.count();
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

export interface OpenAcceptStep {
  surface: Pick<RecoverySurface, "emit">;
  wire: readonly HttpObservation[];
  heartbeatMs: number;
  host: string;
  scenario: string;
  id: string;
  hold: AnswerHold;
  lines: (key: string) => RecoveryLines | Promise<RecoveryLines>;
  reached: () => { users: number; cards: number } | Promise<{ users: number; cards: number }>;
  sound: () => void;
  meets: boolean;
}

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

export const RECOVERY_WINDOWS = [
  "accept-never",
  "accept-dropped",
  "slash-never",
  "before-bound",
  "after-bound",
  "receipt-never",
] as const;
export type RecoveryWindow = (typeof RECOVERY_WINDOWS)[number];

export const UNDECIDED_GONE_LINE =
  "Held: the session has not confirmed whether this message arrived. Sending it again may run it twice.";

export async function recoveryWindows(
  proof: HostProof,
  wire: readonly HttpObservation[],
  heartbeatMs: number,
  goneHorizonMs: number,
  scenarios: readonly RecoveryWindow[] = RECOVERY_WINDOWS
): Promise<void> {
  const { host, page, emit, latest } = proof;
  const earlier = proof.session;
  for (const scenario of scenarios) {
    if (scenario === "accept-dropped") await proof.resume(earlier);
    else if (
      !proof.alive(proof.current) ||
      ((scenario === "slash-never" || scenario === "receipt-never") && !proof.launched)
    )
      await proof.fresh();
    await proof.open();
    const token = `recovery-${crypto.randomUUID()}`;
    let body = `${token}. Reply ok.`;
    if (scenario === "slash-never") body = host === "pi" ? "/record" : `/unknown-${token}`;
    const held =
      scenario === "slash-never"
        ? proof.arm("reply")
        : scenario === "receipt-never"
          ? proof.arm("written", true, undefined, true)
          : proof.arm("accept", scenario === "accept-dropped");
    const accept = scenario === "slash-never" ? proof.holdAnswer("accept") : undefined;
    const record = scenario === "receipt-never" ? proof.arm("handoff") : undefined;
    const id = await proof.send(body);
    const sentAt = Date.now();
    if (record !== undefined) {
      await waitFor("the host's handoff request of the Send", () => record.id === id);
      await span(
        3 * heartbeatMs,
        "three heartbeat intervals while the handoff request is held, to expose an early native write"
      );
      const native = proof.counts(token);
      requireCondition(
        native.users === 0 && native.cards === 0,
        `the ${host} host took the Send before Dispatch recorded its handoff`
      );
      record.release.resolve();
    }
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
    await waitFor("the actual accept, refusal or written-receipt request", () => held.id === id);
    if (record !== undefined)
      requireCondition(
        wire.some(
          (row) =>
            row.kind === "handoff" &&
            row.id === id &&
            row.attempt === record.attempt &&
            row.phase === "response" &&
            row.status === 200
        ),
        `Dispatch did not answer the ${host} host's handoff request 200`
      );
    if (scenario === "slash-never") await proof.requireUnwrittenRefusal(id, refusedToken);
    if (scenario === "receipt-never") {
      const native = proof.counts(token);
      requireCondition(
        native.users === 1 && native.cards === 0,
        `invalid ${host} receipt-never premise: the host's written receipt does not follow exactly one native row`
      );
    }
    await proof.stop(
      scenario === "slash-never" || scenario === "receipt-never" ? "SIGKILL" : "SIGTERM"
    );
    if (scenario === "receipt-never") proof.disarm(held);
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
    } else if (scenario === "receipt-never") {
      await waitFor("the proxy to drop the stopped host's held written receipt", () =>
        wire.some((row) => row.id === id && row.kind === "written" && row.phase === "dropped")
      );
      const accepted = await latest(id);
      const acceptedAt = Date.parse(accepted.accepted_at ?? "");
      requireCondition(
        Number.isFinite(acceptedAt) &&
          accepted.attempt === held.attempt &&
          accepted.attempt === record?.attempt &&
          accepted.handoff === "recorded" &&
          !!accepted.handed_over_at &&
          accepted.write_receipt === "pending" &&
          !accepted.written_at,
        `invalid ${host} receipt-never premise: ${JSON.stringify(accepted)}`
      );
      await waitFor("the listener to declare the killed host gone", proof.gone);
      await span(
        Math.max(0, acceptedAt + goneHorizonMs - Date.now()) + 15_000,
        "the gone deadline plus time for Dispatch's reconciliation of a Send with a recorded handoff"
      );
      const kept = await latest(id);
      requireCondition(
        kept.attempt === accepted.attempt &&
          kept.accepted_at === accepted.accepted_at &&
          kept.handoff === "recorded" &&
          kept.handed_over_at === accepted.handed_over_at &&
          kept.write_receipt === "pending" &&
          kept.state !== "failed" &&
          !kept.written_at &&
          !kept.write_receipt_expired_at,
        `at its gone deadline Dispatch did not keep the ${host} host's accepted attempt pending: ${JSON.stringify(kept)}`
      );
      await page.reload();
      const row = page.locator(sendRowSelector(id));
      await row.getByText(UNDECIDED_GONE_LINE, { exact: true }).waitFor();
      requireCondition(
        (await row.getByText(/Not delivered:/).count()) === 0 &&
          (await row.getByRole("button", { name: "Retry" }).count()) === 0,
        "the live view calls the written Send not delivered or offers Retry"
      );
      await page.screenshot({
        path: join(proof.evidence, "screenshots", `${host}-${id}-handed-gone.png`),
      });
      outcome = { kept, shown: await row.allInnerTexts() };
      await proof.start(true);
      await proof.once(id, token);
      const written = await latest(id);
      requireCondition(
        written.attempt === accepted.attempt && written.accepted_at === accepted.accepted_at,
        `the resumed ${host} host wrote a different attempt: ${JSON.stringify(written)}`
      );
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
    if (proof.alive(proof.current)) await proof.stop("SIGTERM");
  }
}
