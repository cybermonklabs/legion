import { Database } from "bun:sqlite";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { handledAttemptKey } from "../../../packages/pi-shared/src/dispatch-user-turn";
import { completeLines } from "../../../packages/test-fixtures/src/transcript-lines";
import { span, until as waitFor } from "../../../packages/test-fixtures/src/wait";
import {
  type AnswerHold,
  type Attempt,
  channelRecoveryStep,
  type Gate,
  type HttpObservation,
  type OwnedProcess,
  openAcceptRecovery,
  type RecoveryLines,
  type RecoverySurface,
  requireCondition,
  requireStoredCommandRefusal,
  sendFromBrowser,
  sendRowSelector,
} from "./session-recovery-host";

export type CodexCapability = "missing" | "disabled" | "untrusted";

export interface ServedCodexSession extends OwnedProcess {
  sessionId: string;
  transcriptPath: string;
  codexHome: string;
  stateDirectory: string;
  decisions: string;
  modelRequests: string;
  evidence: string;
}

export interface ServedCodex extends ServedCodexSession {
  kind: "served-codex-ready";
  capability: CodexCapability;
  version: string;
  installed: string;
}

export function codexNativeQueue(
  codexHome: string,
  session: string
): { items: number | undefined; revision: number } {
  const db = new Database(join(codexHome, "queue_1.sqlite"), { readonly: true });
  try {
    return {
      items: db
        .query<{ count: number }, [string]>(
          "SELECT count(*) AS count FROM queued_items WHERE thread_id = ?"
        )
        .get(session)?.count,
      revision:
        db
          .query<{ revision: number }, [string]>(
            "SELECT revision FROM queued_thread_revisions WHERE thread_id = ?"
          )
          .get(session)?.revision ?? 0,
    };
  } finally {
    db.close();
  }
}

export function isCodexUserRow(
  row: { type?: unknown; payload?: { role?: unknown } },
  text: string
): boolean {
  return (
    row.type === "response_item" &&
    row.payload?.role === "user" &&
    JSON.stringify(row.payload).includes(text)
  );
}

export function codexUserRows(transcriptPath: string, id: string): number {
  return completeLines(readFileSync(transcriptPath, "utf8"))
    .map((line) => JSON.parse(line))
    .filter((row) => isCodexUserRow(row, id)).length;
}

export async function openCodexLiveView(
  surface: RecoverySurface,
  fixture: ServedCodexSession,
  listener: string,
  scenario: string
): Promise<void> {
  const { page } = surface;
  await waitFor("the installed Codex MCP plugin's live registration", async () => {
    requireCondition(
      surface.alive(fixture),
      `the ${scenario} Codex host exited before registration`
    );
    const answer = await fetch(`${listener}/v1/registry/${fixture.sessionId}`);
    return answer.ok && (await answer.json()).state === "live";
  });
  await page.goto(`${surface.dispatch}/agents/${fixture.sessionId}/live`);
  await page.getByRole("combobox", { name: "Delivery mode" }).selectOption("steer");
  await page.getByTestId("agent-composer").waitFor();
}

export async function codexAdmission(
  surface: RecoverySurface,
  fixture: ServedCodex,
  wire: readonly HttpObservation[],
  listener: string
): Promise<void> {
  requireCondition(fixture.version === "codex-cli 0.154.0", "the served Codex version changed");
  await refusedSend(surface, fixture, wire, listener, "codex", `admission-${fixture.capability}`);
}

export async function refusedSend(
  surface: RecoverySurface,
  fixture: ServedCodexSession,
  wire: readonly HttpObservation[],
  listener: string,
  host: string,
  scenario: string
): Promise<void> {
  const { page, emit, latest } = surface;
  const { sessionId: session } = fixture;
  await openCodexLiveView(surface, fixture, listener, scenario);
  const modelPosts = () =>
    readFileSync(fixture.modelRequests, "utf8")
      .split("\n")
      .filter(Boolean)
      .map((line) => JSON.parse(line))
      .filter((row) => row.thread_id === session).length;
  const beforePosts = modelPosts();
  const beforeQueue = codexNativeQueue(fixture.codexHome, session);
  requireCondition(
    beforeQueue.items === 0,
    "the idle Codex fixture already has native queue items"
  );
  const sentAt = Date.now();
  const id = await sendFromBrowser(
    surface,
    host,
    session,
    `recovery-${crypto.randomUUID()}. Reply ok.`
  );
  const accepted = () => requests(wire, id, "accept");
  const receipt = await waitFor("the live Codex host's admission outcome", async () => {
    requireCondition(
      surface.alive(fixture),
      `the ${scenario} Codex host died before the Send's outcome`
    );
    const attempt = await latest(id);
    return attempt.state === "failed" ||
      attempt.write_receipt === "written" ||
      attempt.write_receipt === "unconfirmed"
      ? attempt
      : undefined;
  });
  requireCondition(
    receipt.state === "failed" &&
      typeof receipt.error === "string" &&
      receipt.error.includes("This Send did not reach the agent:") &&
      receipt.error.includes("UserPromptSubmit") &&
      receipt.error.includes("Enable and trust") &&
      receipt.error.includes("/hooks"),
    `Codex did not store the actionable admission failure: Dispatch holds the Send ${receipt.state}, write receipt ${receipt.write_receipt ?? "none"}, error ${JSON.stringify(receipt.error ?? null)}, after ${accepted()} accept requests and with ${codexUserRows(fixture.transcriptPath, id)} native user rows`
  );
  const notice = page.locator(sendRowSelector(id)).getByTestId("agent-delivery-notice");
  await notice.filter({ hasText: `Failed: ${receipt.error}` }).waitFor();
  requireCondition(
    (await notice.filter({ hasText: /Waiting for the session|Not delivered:/ }).count()) === 0,
    "the refused Codex Send still shows Waiting or Not delivered"
  );
  const refusedAfterMs = Date.now() - sentAt;
  await waitFor("the Codex production relay's settled frame", () => surface.drained(session));
  const accepts = accepted();
  requireCondition(accepts === 0, "the unavailable admission hook made an accept request");
  requireCondition(
    !receipt.accepted_as && !receipt.accepted_at,
    "the unavailable admission hook accepted the Send"
  );
  requireCondition(
    receipt.write_receipt !== "written" && !receipt.written_at,
    "Codex fabricated a native write receipt"
  );
  const nativeRows = codexUserRows(fixture.transcriptPath, id);
  requireCondition(nativeRows === 0, "the refused Send became a native Codex user row");
  const inbox = join(fixture.stateDirectory, "codex-inbox", encodeURIComponent(session));
  const inboxFiles = existsSync(inbox)
    ? [...new Bun.Glob("**/*.json").scanSync({ cwd: inbox, absolute: true })]
    : [];
  const inboxHandoffs = inboxFiles.filter((file) => readFileSync(file, "utf8").includes(id)).length;
  requireCondition(inboxHandoffs === 0, "the refused Send entered the plugin's inbox");
  const turnsFile = join(fixture.stateDirectory, "turns", `${encodeURIComponent(session)}.json`);
  const turns = existsSync(turnsFile) ? JSON.parse(readFileSync(turnsFile, "utf8")) : {};
  requireCondition(
    !(turns.host_queued ?? []).some((key: string) => key.startsWith(`${id}#`)),
    "the refused Send acquired a native queue handoff record"
  );
  const afterQueue = codexNativeQueue(fixture.codexHome, session);
  requireCondition(
    afterQueue.items === 0 && afterQueue.revision === beforeQueue.revision,
    "the refused Send changed the native Codex queue"
  );
  const postsAdded = modelPosts() - beforePosts;
  requireCondition(postsAdded === 0, "the refused Send sampled the model");
  requireCondition(
    !existsSync(fixture.decisions) || readFileSync(fixture.decisions, "utf8").trim() === "",
    "the unavailable admission hook executed"
  );
  requireCondition(surface.alive(fixture), "the native Codex PID died during the browser proof");
  const screenshot = join(surface.evidence, "screenshots", `${host}-${scenario}-${id}-failed.png`);
  await page.screenshot({ path: screenshot });
  requireCondition(surface.alive(fixture), "the native Codex PID died during the screenshot");
  emit({
    kind: "scenario-complete",
    host,
    scenario,
    session,
    id,
    pid: fixture.pid,
    start: fixture.start,
    hostAlive: surface.alive(fixture),
    elapsedMs: refusedAfterMs,
    accepts,
    nativeUserRows: nativeRows,
    inboxHandoffs,
    queueRevisionBefore: beforeQueue.revision,
    queueRevisionAfter: afterQueue.revision,
    modelPostsAdded: postsAdded,
    receipt,
    notice: await notice.allTextContents(),
    screenshot,
    fixtureEvidence: fixture.evidence,
  });
}

export interface CodexRecoveryProcess {
  owned: OwnedProcess;
  output: string;
  stderr: string;
  input: (line: string) => void;
}

export interface CodexRecoverySetup extends RecoverySurface {
  listener: string;
  heartbeatMs: number;
  goneHorizonMs: number;
  arm: (kind: Gate["kind"], drop?: boolean) => Gate;
  holdAnswer: (kind: AnswerHold["kind"]) => AnswerHold;
  stopGroup: (owned: OwnedProcess, signal: "SIGTERM" | "SIGKILL") => Promise<void>;
  start: (directory: string, name: string, argv: string[]) => CodexRecoveryProcess;
  storedFrame: (
    subject: string,
    id: string
  ) => Promise<{ subject: string; raw: string } | undefined>;
}

type ChildRecord = { kind: string } & Record<string, unknown>;

interface Registered {
  kind: "registered";
  subject: string;
  commandRefusal: string;
  admissionRefusal: string;
}

interface RecoveryCase {
  scenario: (typeof CODEX_RECOVERY_CASES)[number];
  session: string;
  directory: string;
  stateDirectory: string;
  take: CodexRecoveryProcess;
  registered: Registered;
}

interface Resumed {
  resume: CodexRecoveryProcess;
  requests: number;
}

export const CODEX_RECOVERY_CASES = [
  "recovery-slash",
  "recovery-untrusted",
  "recovery-written",
  "recovery-record-pending",
] as const;

const UNDECIDED_GONE_LINE =
  "Held: the session has not confirmed whether this message arrived. Sending it again may run it twice.";

export async function codexRecovery(
  setup: CodexRecoverySetup,
  wire: readonly HttpObservation[],
  cases: readonly (typeof CODEX_RECOVERY_CASES)[number][] = CODEX_RECOVERY_CASES
): Promise<void> {
  if (cases.includes("recovery-slash")) await codexRecoverySlash(setup, wire);
  if (cases.includes("recovery-untrusted")) await codexRecoveryUntrusted(setup, wire);
  if (cases.includes("recovery-written")) await codexRecoveryWritten(setup, wire);
  if (cases.includes("recovery-record-pending")) await codexRecoveryRecordPending(setup, wire);
}

async function codexRecoverySlash(
  setup: CodexRecoverySetup,
  wire: readonly HttpObservation[]
): Promise<void> {
  const { page, latest } = setup;
  const recovery = await registerTake(setup, "recovery-slash");
  const held = setup.arm("reply");
  const accept = setup.holdAnswer("accept");
  const id = await handOver(setup, recovery, `/unknown-recovery-${crypto.randomUUID()}`);
  await openAcceptRecovery({
    surface: setup,
    wire,
    heartbeatMs: setup.heartbeatMs,
    host: "codex",
    scenario: "recovery-slash",
    id,
    hold: accept,
    lines: (key) => {
      const said: RecoveryLines = {};
      for (const row of records(recovery.take)) {
        const step =
          row.kind === "log" && typeof row.text === "string"
            ? channelRecoveryStep(row.text, key)
            : undefined;
        if (step !== undefined) said[step] ??= recovery.take.output;
      }
      return said;
    },
    reached: () => {
      const rows = records(recovery.take);
      return {
        users: rows.filter((row) => row.kind === "queue-called").length,
        cards: rows.filter((row) => row.kind === "card").length,
      };
    },
    sound: () => requireSound(setup, recovery.take, 0),
    meets: true,
  });
  await waitFor("the held refusal reply of the slash Send", () => {
    requireSound(setup, recovery.take, 0);
    return held.id !== undefined;
  });
  requireCondition(held.id === id, "the proxy held another message's reply");
  requireOneRefusedReply(wire, id, "the original session frame's refusal of the slash Send");
  await killTake(
    setup,
    recovery,
    id,
    "invalid slash premise: the Send is not an accepted, unwritten and unanswered attempt"
  );
  const killedAt = Date.now();
  held.release.resolve();
  await waitFor("the proxy to answer the held refusal unforwarded", () =>
    replyPosts(wire, id).some((row) => row.phase === "dropped")
  );
  requireCondition(!(await latest(id)).reply_id, "the killed process's refusal was stored");
  await waitFor(
    "Dispatch's persisted unconfirmed outcome",
    async () => (await latest(id)).write_receipt === "unconfirmed"
  );
  const unconfirmedAfterMs = Date.now() - killedAt;
  await requireNotice(
    setup,
    recovery.session,
    id,
    /Not delivered:.*may still arrive if the session resumes/s
  );
  const deadlineScreenshot = join(
    setup.evidence,
    "screenshots",
    `codex-recovery-slash-${id}-deadline.png`
  );
  await page.screenshot({ path: deadlineScreenshot });
  const expired = await latest(id);
  const resumeFrom = wire.length;
  const resumed = await resumeRecovery(setup, wire, recovery, id, "ready");
  requireOneRefusedReply(
    wire.slice(resumeFrom),
    id,
    "the resumed session's refusal of the slash Send"
  );
  const stored = await latest(id);
  const answers = await answersTo(setup, id);
  const [answer] = answers;
  requireCondition(
    answers.length === 1 &&
      answer !== undefined &&
      stored.reply_id === answer.id &&
      answer.author.kind === "session" &&
      answer.author.id === recovery.session &&
      answer.body === recovery.registered.commandRefusal &&
      stored.state === "sent",
    "Dispatch did not store exactly one refusal of the slash Send from the resumed session"
  );
  await requireStoredCommandRefusal(setup, recovery.session, id);
  await complete(setup, wire, recovery, id, resumed, stored, {
    unconfirmedAfterMs,
    expired,
    deadlineScreenshot,
    reply: answers[0],
  });
}

async function codexRecoveryUntrusted(
  setup: CodexRecoverySetup,
  wire: readonly HttpObservation[]
): Promise<void> {
  const { page, latest } = setup;
  const recovery = await registerTake(setup, "recovery-untrusted");
  const id = await handOver(setup, recovery, `recovery-${crypto.randomUUID()}. Reply ok.`);
  await waitFor("the accepted Send's native queue call", () => {
    requireSound(setup, recovery.take, 1);
    return records(recovery.take).some(
      (row) => row.kind === "queue-called" && row.messageId === id
    );
  });
  const accepted = await killTake(
    setup,
    recovery,
    id,
    "invalid premise: the Send is not an accepted, unwritten and unanswered attempt"
  );
  const key = handledAttemptKey(id, accepted.attempt);
  const turns = JSON.parse(
    readFileSync(
      join(recovery.stateDirectory, "turns", `${encodeURIComponent(recovery.session)}.json`),
      "utf8"
    )
  ) as { receipt_states?: [string, string][]; host_queued?: string[] };
  requireCondition(
    (turns.receipt_states ?? []).some(
      ([reserved, status]) => reserved === key && status === "reserved"
    ) && !(turns.host_queued ?? []).includes(key),
    "the stopped process left no accepted, unwritten reservation"
  );
  const resumed = await resumeRecovery(setup, wire, recovery, id, "untrusted");
  const stored = await latest(id);
  requireCondition(
    stored.state === "failed" &&
      stored.error === recovery.registered.admissionRefusal &&
      stored.error.includes("/hooks") &&
      !stored.reply_id &&
      stored.write_receipt !== "written",
    "Dispatch did not store the plugin's admission refusal of the accepted Send"
  );
  const notice = page.locator(sendRowSelector(id)).getByTestId("agent-delivery-notice");
  await requireNotice(setup, recovery.session, id, `Failed: ${stored.error}`);
  requireCondition(
    (await notice.filter({ hasText: /Waiting for the session|Not delivered:/ }).count()) === 0,
    "the refused Send still shows Waiting or Not delivered"
  );
  const screenshot = join(
    setup.evidence,
    "screenshots",
    `codex-recovery-untrusted-${id}-failed.png`
  );
  await page.screenshot({ path: screenshot });
  await complete(setup, wire, recovery, id, resumed, stored, {
    notice: await notice.textContent(),
    screenshot,
  });
}

async function codexRecoveryWritten(
  setup: CodexRecoverySetup,
  wire: readonly HttpObservation[]
): Promise<void> {
  const { page, latest } = setup;
  const recovery = await registerTake(setup, "recovery-written");
  const record = setup.arm("handoff");
  const id = await handOver(setup, recovery, `recovery-${crypto.randomUUID()}. Reply ok.`);
  await waitFor("the Codex session's handoff record of the Send", () => {
    requireSound(setup, recovery.take, 0);
    return record.id === id;
  });
  await span(
    3 * setup.heartbeatMs,
    "three heartbeats while the Send's handoff record is held: a Codex session that queues the " +
      "Send before Dispatch holds its record leaves no event to wait for"
  );
  requireSound(setup, recovery.take, 0);
  record.release.resolve();
  await waitFor("the accepted Send's native queue call", () => {
    requireSound(setup, recovery.take, 1);
    return records(recovery.take).some(
      (row) => row.kind === "queue-called" && row.messageId === id
    );
  });
  const accepted = await killTake(
    setup,
    recovery,
    id,
    "invalid premise: the Send Codex holds is not an accepted, unwritten and unanswered attempt"
  );
  const acceptedAt = Date.parse(accepted.accepted_at ?? "");
  requireCondition(Number.isFinite(acceptedAt), "the accepted Send has no accept time");
  await waitFor("the listener to declare the killed Codex session gone", async () => {
    const answer = await fetch(
      `${setup.listener}/v1/registry/${recovery.session}?include=unresponsive`
    );
    return answer.status === 404 && (await answer.json()).state === "gone";
  });
  await span(
    Math.max(0, acceptedAt + setup.goneHorizonMs - Date.now()) + 15_000,
    "the gone deadline of a Send Codex holds, which Dispatch keeps handed over and leaves no " +
      "event to wait for"
  );
  const kept = await latest(id);
  requireCondition(
    kept.write_receipt === "pending" && kept.state !== "failed" && !kept.write_receipt_expired_at,
    `at its gone deadline Dispatch called the Send that Codex holds not delivered: ${JSON.stringify(kept)}`
  );
  requireCondition(
    kept.handoff === "recorded" && !!kept.handed_over_at,
    `the Codex session handed the Send over with no handed-over record in Dispatch: ${JSON.stringify(kept)}`
  );
  await requireNotice(setup, recovery.session, id, UNDECIDED_GONE_LINE);
  const row = page.locator(sendRowSelector(id));
  requireCondition(
    (await row.getByText(/Not delivered:/).count()) === 0,
    "the live view calls a Send Codex holds not delivered"
  );
  const screenshot = join(
    setup.evidence,
    "screenshots",
    `codex-recovery-written-${id}-handed-gone.png`
  );
  await page.screenshot({ path: screenshot });
  const resume = setup.start(recovery.directory, "resume", [
    "resume",
    recovery.session,
    recovery.stateDirectory,
    "ready",
    String(setup.heartbeatMs),
  ]);
  await waitFor("the resumed process's one native queue call of the Send", () => {
    requireSound(setup, resume, 1);
    return records(resume).some((row) => row.kind === "queue-called" && row.messageId === id);
  });
  await waitFor("three further recovery passes, one per heartbeat", () => {
    requireSound(setup, resume, 1);
    return recoveryPasses(resume) >= 4;
  });
  await complete(setup, wire, recovery, id, { resume, requests: 0 }, kept, {
    shown: await row.allInnerTexts(),
    screenshot,
  });
}

// The process dies while Dispatch has not taken the Send's handoff record, so the Send is
// accepted with its handoff pending and Codex never had it; the resumed process's recovery must
// record the handoff before it queues the Send.
async function codexRecoveryRecordPending(
  setup: CodexRecoverySetup,
  wire: readonly HttpObservation[]
): Promise<void> {
  const recovery = await registerTake(setup, "recovery-record-pending");
  const dying = setup.arm("handoff", true);
  const id = await handOver(setup, recovery, `recovery-${crypto.randomUUID()}. Reply ok.`);
  await waitFor("the Codex session's handoff record of the Send", () => {
    requireSound(setup, recovery.take, 0);
    return dying.id === id;
  });
  const accepted = await killTake(
    setup,
    recovery,
    id,
    "invalid premise: the Send whose record is held is not an accepted, unwritten and unanswered attempt"
  );
  dying.release.resolve();
  requireCondition(
    accepted.handoff === "pending" &&
      !accepted.handed_over_at &&
      !records(recovery.take).some((row) => row.kind === "queue-called"),
    `invalid premise: the killed process's Send has no pending handoff: ${JSON.stringify(accepted)}`
  );
  const expired = await waitFor("the gone deadline to settle the unoffered Send", async () => {
    const attempt = await setup.latest(id);
    return attempt.write_receipt_expired_at ? attempt : undefined;
  });
  requireCondition(
    expired.attempt === accepted.attempt &&
      expired.handoff === "pending" &&
      expired.state === "failed" &&
      expired.write_receipt === "unconfirmed" &&
      !expired.handed_over_at &&
      !expired.written_at &&
      !expired.reply_id,
    `the unoffered Send did not expire: ${JSON.stringify(expired)}`
  );
  await requireNotice(setup, recovery.session, id, /Not delivered:/);
  const row = setup.page.locator(sendRowSelector(id));
  requireCondition(
    (await row.getByRole("button", { name: "Retry" }).count()) === 0,
    "the accepted Send offered Retry despite possible recovery"
  );
  const record = setup.arm("handoff");
  const resume = setup.start(recovery.directory, "resume", [
    "resume",
    recovery.session,
    recovery.stateDirectory,
    "ready",
    String(setup.heartbeatMs),
  ]);
  await waitFor("the resumed process's handoff record of the Send", () => {
    requireSound(setup, resume, 0);
    return record.id === id;
  });
  await span(
    3 * setup.heartbeatMs,
    "three heartbeats while the resumed process's handoff record is held: a process that queues " +
      "the Send before Dispatch holds its record leaves no event to wait for"
  );
  requireSound(setup, resume, 0);
  record.release.resolve();
  await waitFor("the resumed process's one native queue call of the Send", () => {
    requireSound(setup, resume, 1);
    return records(resume).some((row) => row.kind === "queue-called" && row.messageId === id);
  });
  await waitFor("three further recovery passes, one per heartbeat", () => {
    requireSound(setup, resume, 1);
    return recoveryPasses(resume) >= 4;
  });
  const recorded = await setup.latest(id);
  requireCondition(
    recorded.handoff === "recorded" &&
      !!recorded.handed_over_at &&
      !recorded.write_receipt_expired_at &&
      recorded.state !== "failed" &&
      recorded.attempt === expired.attempt,
    `the resumed process queued the Send with no handed-over record in Dispatch: ${JSON.stringify(recorded)}`
  );
  await complete(setup, wire, recovery, id, { resume, requests: 0 }, accepted, { expired, recorded });
}

async function registerTake(
  setup: CodexRecoverySetup,
  scenario: RecoveryCase["scenario"]
): Promise<RecoveryCase> {
  const { page } = setup;
  const session = crypto.randomUUID();
  const directory = join(setup.evidence, `codex-${scenario}`);
  const stateDirectory = join(directory, "state");
  const take = setup.start(directory, "take", [
    "take",
    session,
    stateDirectory,
    String(setup.heartbeatMs),
  ]);
  const registered = await waitFor("the Codex session process's registration", () => {
    requireSound(setup, take, 0);
    return records(take).find((row): row is ChildRecord & Registered => row.kind === "registered");
  });
  await waitFor("the registered Codex session to read live", async () => {
    const answer = await fetch(`${setup.listener}/v1/registry/${session}`);
    return answer.ok && (await answer.json()).state === "live";
  });
  await page.goto(`${setup.dispatch}/agents/${session}/live`);
  await page.getByRole("combobox", { name: "Delivery mode" }).selectOption("steer");
  await page.getByTestId("agent-composer").waitFor();
  return { scenario, session, directory, stateDirectory, take, registered };
}

async function handOver(
  setup: CodexRecoverySetup,
  recovery: RecoveryCase,
  body: string
): Promise<string> {
  const id = await sendFromBrowser(setup, "codex", recovery.session, body);
  const frame = await waitFor("the listener's stored frame of the Send", () =>
    setup.storedFrame(recovery.registered.subject, id)
  );
  recovery.take.input(JSON.stringify(frame));
  return id;
}

async function killTake(
  setup: CodexRecoverySetup,
  recovery: RecoveryCase,
  id: string,
  premise: string
): Promise<Attempt> {
  const attempt = await setup.latest(id);
  requireCondition(
    attempt.accepted_as === "user_turn" &&
      attempt.write_receipt === "pending" &&
      !attempt.written_at &&
      !attempt.reply_id,
    premise
  );
  await setup.stopGroup(recovery.take.owned, "SIGKILL");
  return attempt;
}

async function resumeRecovery(
  setup: CodexRecoverySetup,
  wire: readonly HttpObservation[],
  recovery: RecoveryCase,
  id: string,
  readiness: "ready" | "untrusted"
): Promise<Resumed> {
  const resumedAt = wire.length;
  const resume = setup.start(recovery.directory, "resume", [
    "resume",
    recovery.session,
    recovery.stateDirectory,
    readiness,
    String(setup.heartbeatMs),
  ]);
  const resumedReplies = () => replyPosts(wire.slice(resumedAt), id);
  await waitFor("the resumed process's first recovery pass", () => {
    requireSound(setup, resume, 0);
    return recoveryPasses(resume) >= 1;
  });
  const posted = resumedReplies().filter((row) => row.phase === "request").length;
  requireCondition(posted === 1, `the resumed process's first pass posted ${posted} replies`);
  await waitFor("three further recovery passes, one per heartbeat", () => {
    requireSound(setup, resume, 0);
    return recoveryPasses(resume) >= 4;
  });
  const replyRequests = resumedReplies().filter((row) => row.phase === "request").length;
  const statuses = resumedReplies()
    .filter((row) => row.phase === "response")
    .map((row) => row.status);
  requireCondition(
    replyRequests === 1 && statuses.length === 1 && statuses[0] !== undefined && statuses[0] < 300,
    `the resumed process posted ${replyRequests} replies, answered ${JSON.stringify(statuses)}`
  );
  return { resume, requests: replyRequests };
}

async function complete(
  setup: CodexRecoverySetup,
  wire: readonly HttpObservation[],
  recovery: RecoveryCase,
  id: string,
  resumed: Resumed,
  receipt: Attempt,
  outcome: Record<string, unknown>
): Promise<void> {
  await setup.stopGroup(resumed.resume.owned, "SIGTERM");
  const replies = replyPosts(wire, id);
  setup.emit({
    kind: "scenario-complete",
    host: "codex",
    scenario: recovery.scenario,
    session: recovery.session,
    id,
    stoppedProcess: recovery.take.owned,
    resumedProcess: resumed.resume.owned,
    replyPosts: {
      requests: replies.filter((row) => row.phase === "request").length,
      dropped: replies.filter((row) => row.phase === "dropped").length,
      statuses: replies.filter((row) => row.phase === "response").map((row) => row.status),
      resumed: resumed.requests,
    },
    recoveryPasses: recoveryPasses(resumed.resume),
    receipt,
    ...outcome,
  });
}

async function requireNotice(
  setup: CodexRecoverySetup,
  session: string,
  id: string,
  expected: RegExp | string
): Promise<void> {
  const { page } = setup;
  await page.goto(`${setup.dispatch}/agents/${session}/live`);
  const row = page.locator(sendRowSelector(id));
  try {
    await row.getByTestId("agent-delivery-notice").filter({ hasText: expected }).waitFor();
  } catch (error) {
    const shown = JSON.stringify(await row.allInnerTexts());
    await page.screenshot({
      path: join(setup.evidence, "screenshots", `codex-${id}-notice-missing.png`),
    });
    throw new Error(`the live view's row of ${id} shows ${shown}, not ${expected}`, {
      cause: error,
    });
  }
}

function requireSound(
  setup: CodexRecoverySetup,
  child: CodexRecoveryProcess,
  queueCalls: number
): void {
  requireCondition(
    setup.alive(child.owned),
    `the Codex recovery process ${child.owned.pid} exited; see ${child.stderr}`
  );
  const rows = records(child);
  const warnings = rows.filter((row) => row.kind === "warning").map((row) => row.text);
  requireCondition(
    warnings.length === 0,
    `the Codex recovery process warned: ${warnings.join("; ")}`
  );
  requireCondition(
    rows.filter((row) => row.kind === "card").length === 0,
    "a person's Send became a card"
  );
  requireCondition(
    rows.filter((row) => row.kind === "queue-called").length <= queueCalls,
    "the Codex recovery process queued a native turn"
  );
}

function records(child: CodexRecoveryProcess): ChildRecord[] {
  return completeLines(readFileSync(child.output, "utf8")).map(
    (line) => JSON.parse(line) as ChildRecord
  );
}

function recoveryPasses(resume: CodexRecoveryProcess): number {
  return records(resume).filter((row) => row.kind === "recovered").length;
}

export function replyPosts(wire: readonly HttpObservation[], id: string): HttpObservation[] {
  return wire.filter((row) => row.id === id && row.kind === "reply");
}

export function requireOneRefusedReply(
  wire: readonly HttpObservation[],
  id: string,
  refusal: string
): void {
  const outcomes = replyPosts(wire, id)
    .filter((row) => row.phase === "request")
    .map((row) => row.command_outcome ?? null);
  requireCondition(
    outcomes.length === 1 && outcomes[0] === "refused",
    `${refusal} reported the command outcomes ${JSON.stringify(outcomes)}, not one "refused"`
  );
}

export function requests(
  wire: readonly HttpObservation[],
  id: string,
  kind: HttpObservation["kind"]
): number {
  return wire.filter((row) => row.id === id && row.kind === kind && row.phase === "request").length;
}

export async function answersTo(surface: RecoverySurface, id: string) {
  const thread = await surface.getThread(id);
  return [thread.message, ...(thread.replies ?? [])].filter(
    (message) => message.in_reply_to === id
  );
}
