import { Database } from "bun:sqlite";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { until as waitFor } from "../../../packages/test-fixtures/src/wait";
import {
  type Gate,
  type HttpObservation,
  type OwnedProcess,
  type RecoverySurface,
  requireCondition,
  sendFromBrowser,
} from "./session-recovery-host";

export type CodexCapability = "missing" | "disabled" | "untrusted";

export interface ServedCodex extends OwnedProcess {
  kind: "served-codex-ready";
  capability: CodexCapability;
  version: string;
  sessionId: string;
  transcriptPath: string;
  codexHome: string;
  stateDirectory: string;
  installed: string;
  decisions: string;
  modelRequests: string;
  evidence: string;
}

export async function codexAdmission(
  surface: RecoverySurface,
  fixture: ServedCodex,
  wire: readonly HttpObservation[],
  listener: string
): Promise<void> {
  const { page, emit, latest } = surface;
  const { sessionId: session, capability } = fixture;
  requireCondition(fixture.version === "codex-cli 0.154.0", "the served Codex version changed");
  await waitFor("the installed Codex MCP plugin's live registration", async () => {
    requireCondition(
      surface.alive(fixture),
      `the ${capability} Codex host exited before registration`
    );
    const answer = await fetch(`${listener}/v1/registry/${session}`);
    return answer.ok && (await answer.json()).state === "live";
  });
  await page.goto(`${surface.dispatch}/agents/${session}/live`);
  await page.getByRole("combobox", { name: "Delivery mode" }).selectOption("steer");
  await page.getByTestId("agent-composer").waitFor();
  const modelPosts = () =>
    readFileSync(fixture.modelRequests, "utf8")
      .split("\n")
      .filter(Boolean)
      .map((line) => JSON.parse(line))
      .filter((row) => row.thread_id === session).length;
  const queueState = () => {
    // This is the published host's durable queue, not a replacement for codex queue.
    const db = new Database(join(fixture.codexHome, "queue_1.sqlite"), { readonly: true });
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
  };
  const beforePosts = modelPosts();
  const beforeQueue = queueState();
  requireCondition(
    beforeQueue.items === 0,
    "the idle Codex fixture already has native queue items"
  );
  const sentAt = Date.now();
  const id = await sendFromBrowser(
    surface,
    "codex",
    session,
    `recovery-${crypto.randomUUID()}. Reply ok.`
  );
  await waitFor("the live Codex host's actionable admission failure", async () => {
    requireCondition(
      surface.alive(fixture),
      `the ${capability} Codex host died before its refusal`
    );
    return (await latest(id)).state === "failed";
  });
  const receipt = await latest(id);
  requireCondition(
    typeof receipt.error === "string" &&
      receipt.error.includes("This Send did not reach the agent:") &&
      receipt.error.includes("UserPromptSubmit") &&
      receipt.error.includes("Enable and trust") &&
      receipt.error.includes("/hooks"),
    "Codex did not store the actionable admission failure"
  );
  const notice = page
    .locator(`[data-message-id="dispatch:${id}"]`)
    .getByTestId("agent-delivery-notice");
  await notice.filter({ hasText: receipt.error ?? "" }).waitFor();
  requireCondition(
    (await notice.filter({ hasText: /Waiting for the session to confirm/ }).count()) === 0,
    "the refused Codex Send still shows Waiting"
  );
  // A drained production consumer places absence assertions after the actual handoff settled.
  await waitFor("the Codex production relay's settled frame", () => surface.drained(session));
  const accepts = wire.filter(
    (row) => row.id === id && row.kind === "accept" && row.phase === "request"
  ).length;
  requireCondition(accepts === 0, "the unavailable admission hook made an accept request");
  requireCondition(
    !receipt.accepted_as && !receipt.accepted_at,
    "the unavailable admission hook accepted the Send"
  );
  requireCondition(
    receipt.write_receipt !== "written" && !receipt.written_at,
    "Codex fabricated a native write receipt"
  );
  const nativeRows = readFileSync(fixture.transcriptPath, "utf8")
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line))
    .filter(
      (row) =>
        row.type === "response_item" &&
        row.payload?.role === "user" &&
        JSON.stringify(row.payload).includes(id)
    ).length;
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
  const afterQueue = queueState();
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
  const screenshot = join(surface.evidence, "screenshots", `codex-${capability}-${id}-failed.png`);
  await page.screenshot({ path: screenshot });
  requireCondition(surface.alive(fixture), "the native Codex PID died during the screenshot");
  emit({
    kind: "scenario-complete",
    host: "codex",
    scenario: `admission-${capability}`,
    session,
    id,
    pid: fixture.pid,
    start: fixture.start,
    hostAlive: surface.alive(fixture),
    elapsedMs: Date.now() - sentAt,
    accepts,
    nativeUserRows: nativeRows,
    inboxHandoffs,
    queueRevisionBefore: beforeQueue.revision,
    queueRevisionAfter: afterQueue.revision,
    modelPostsAdded: postsAdded,
    receipt,
    screenshot,
    fixtureEvidence: fixture.evidence,
  });
}

/** One session process of the Codex recovery scenario
 *  (`packages/claude-envoy/tests/codex-served-recovery.ts`), a child the driver owns. */
export interface CodexRecoveryProcess {
  owned: OwnedProcess;
  // The process's JSON records, one per line, and its stderr.
  output: string;
  stderr: string;
  // Writes one line to the process's stdin and closes it; only a `take` process has a stdin.
  input: (line: string) => void;
}

export interface CodexRecoverySetup extends RecoverySurface {
  listener: string;
  heartbeatMs: number;
  // `drop` defaults to true for a reply.
  arm: (kind: Gate["kind"], drop?: boolean) => Gate;
  stopGroup: (owned: OwnedProcess, signal: "SIGTERM" | "SIGKILL") => Promise<void>;
  // Starts the session process with `argv` in `directory`, its records in `<name>.jsonl` there.
  start: (directory: string, name: string, argv: string[]) => CodexRecoveryProcess;
  // The frame the listener stored on `subject` for the message `id`, once the stream holds it.
  storedFrame: (
    subject: string,
    id: string
  ) => Promise<{ subject: string; raw: string } | undefined>;
}

// One JSON line a session process of this scenario wrote.
type ChildRecord = { kind: string } & Record<string, unknown>;

// The `registered` record, which carries the plugin's own refusal texts.
interface Registered {
  kind: "registered";
  subject: string;
  commandRefusal: string;
  admissionRefusal: string;
}

/**
 * Codex's recovery after its process ends, through the plugin's real router, user-turn state,
 * Dispatch client and reply function against the served stack's Dispatch, behind the driver's
 * proxy. Each case registers a new session id, which the live view lists, sends from its live view,
 * hands the stored frame to a `take` process, ends that process, and resumes the session in a
 * `resume` process whose recovery runs at start and at each heartbeat.
 *
 * - `recovery-slash`: an unknown `/` command's refusal reply is held, the process is killed and
 *   the reply dropped; Dispatch must expire the attempt, and the resumed process must store the
 *   refusal once and post nothing on three later heartbeats.
 * - `recovery-untrusted`: Dispatch accepts a plain Send and the process is killed in the native
 *   queue call; the resumed process, whose admission hook is not trusted, must store the plugin's
 *   refusal once, post nothing on three later heartbeats, and the live view must show the Send
 *   failed with the `/hooks` step.
 */
export async function codexRecovery(
  setup: CodexRecoverySetup,
  wire: readonly HttpObservation[]
): Promise<void> {
  const { page, emit, latest, getThread } = setup;
  const records = (child: CodexRecoveryProcess) =>
    readFileSync(child.output, "utf8")
      .split("\n")
      .slice(0, -1)
      .filter(Boolean)
      .map((line) => JSON.parse(line) as ChildRecord);
  // A process that exited, warned, queued a native turn or showed a card fails the case at once.
  const requireSound = (child: CodexRecoveryProcess, queueCalls: number) => {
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
  };
  // Opens the session's live view, as a person coming back to it, and waits for the Send's row to
  // show the notice `expected`; a failure says what the row shows instead and keeps a screenshot.
  const requireNotice = async (session: string, id: string, expected: RegExp | string) => {
    await page.goto(`${setup.dispatch}/agents/${session}/live`);
    const row = page.locator(`[data-message-id="dispatch:${id}"]`);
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
  };
  for (const scenario of ["recovery-slash", "recovery-untrusted"] as const) {
    const slash = scenario === "recovery-slash";
    const session = crypto.randomUUID();
    const directory = join(setup.evidence, `codex-${scenario}`);
    const stateDirectory = join(directory, "state");
    const take = setup.start(directory, "take", ["take", session, stateDirectory]);
    const registered = await waitFor("the Codex session process's registration", () => {
      requireSound(take, 0);
      return records(take).find(
        (row): row is ChildRecord & Registered => row.kind === "registered"
      );
    });
    await waitFor("the registered Codex session to read live", async () => {
      const answer = await fetch(`${setup.listener}/v1/registry/${session}`);
      return answer.ok && (await answer.json()).state === "live";
    });
    await page.goto(`${setup.dispatch}/agents/${session}/live`);
    await page.getByRole("combobox", { name: "Delivery mode" }).selectOption("steer");
    await page.getByTestId("agent-composer").waitFor();
    const token = `recovery-${crypto.randomUUID()}`;
    const held = slash ? setup.arm("reply") : undefined;
    const id = await sendFromBrowser(
      setup,
      "codex",
      session,
      slash ? `/unknown-${token}` : `${token}. Reply ok.`
    );
    const frame = await waitFor("the listener's stored frame of the Send", () =>
      setup.storedFrame(registered.subject, id)
    );
    take.input(JSON.stringify(frame));
    const replies = () => wire.filter((row) => row.id === id && row.kind === "reply");
    // The fields this case adds to its scenario-complete record.
    let outcome: Record<string, unknown> = {};
    if (held !== undefined) {
      await waitFor("the held refusal reply of the slash Send", () => {
        requireSound(take, 0);
        return held.id !== undefined;
      });
      requireCondition(held.id === id, "the proxy held another message's reply");
      const before = await latest(id);
      requireCondition(
        before.accepted_as === "user_turn" &&
          before.write_receipt === "pending" &&
          !before.written_at &&
          !before.reply_id,
        "invalid slash premise: the Send is not an accepted, unwritten and unanswered attempt"
      );
      await setup.stopGroup(take.owned, "SIGKILL");
      const killedAt = Date.now();
      held.release.resolve();
      await waitFor("the proxy to answer the held refusal unforwarded", () =>
        replies().some((row) => row.phase === "dropped")
      );
      requireCondition(!(await latest(id)).reply_id, "the killed process's refusal was stored");
      await waitFor(
        "Dispatch's persisted unconfirmed outcome",
        async () => (await latest(id)).write_receipt === "unconfirmed"
      );
      const unconfirmedAfterMs = Date.now() - killedAt;
      await requireNotice(session, id, /Not delivered:.*may still arrive if the session resumes/s);
      const screenshot = join(
        setup.evidence,
        "screenshots",
        `codex-${scenario}-${id}-deadline.png`
      );
      await page.screenshot({ path: screenshot });
      outcome = { unconfirmedAfterMs, expired: await latest(id), deadlineScreenshot: screenshot };
    } else {
      await waitFor("the accepted Send's native queue call", () => {
        requireSound(take, 1);
        return records(take).some((row) => row.kind === "queue-called" && row.messageId === id);
      });
      const accepted = await latest(id);
      requireCondition(
        accepted.accepted_as === "user_turn" &&
          accepted.write_receipt === "pending" &&
          !accepted.written_at &&
          !accepted.reply_id,
        "invalid premise: the Send is not an accepted, unwritten and unanswered attempt"
      );
      await setup.stopGroup(take.owned, "SIGKILL");
      const key = `${id}#${accepted.attempt}`;
      const turns = JSON.parse(
        readFileSync(join(stateDirectory, "turns", `${encodeURIComponent(session)}.json`), "utf8")
      ) as { receipt_states?: [string, string][]; host_queued?: string[] };
      requireCondition(
        (turns.receipt_states ?? []).some(
          ([reserved, status]) => reserved === key && status === "reserved"
        ) && !(turns.host_queued ?? []).includes(key),
        "the stopped process left no accepted, unwritten reservation"
      );
    }
    const resumedAt = wire.length;
    const resume = setup.start(directory, "resume", [
      "resume",
      session,
      stateDirectory,
      slash ? "ready" : "untrusted",
      String(setup.heartbeatMs),
    ]);
    const passes = () => records(resume).filter((row) => row.kind === "recovered").length;
    const resumedReplies = () =>
      wire.slice(resumedAt).filter((row) => row.id === id && row.kind === "reply");
    await waitFor("the resumed process's first recovery pass", () => {
      requireSound(resume, 0);
      return passes() >= 1;
    });
    const posted = resumedReplies().filter((row) => row.phase === "request").length;
    requireCondition(posted === 1, `the resumed process's first pass posted ${posted} replies`);
    await waitFor("three further recovery passes, one per heartbeat", () => {
      requireSound(resume, 0);
      return passes() >= 4;
    });
    const requests = resumedReplies().filter((row) => row.phase === "request").length;
    const statuses = resumedReplies()
      .filter((row) => row.phase === "response")
      .map((row) => row.status);
    requireCondition(
      requests === 1 && statuses.length === 1 && statuses[0] !== undefined && statuses[0] < 300,
      `the resumed process posted ${requests} replies, answered ${JSON.stringify(statuses)}`
    );
    const stored = await latest(id);
    if (slash) {
      const thread = await getThread(id);
      const answers = [thread.message, ...(thread.replies ?? [])].filter(
        (message) => message.in_reply_to === id
      );
      requireCondition(
        answers.length === 1 &&
          stored.reply_id === answers[0].id &&
          answers[0].author.kind === "session" &&
          answers[0].author.id === session &&
          answers[0].body === registered.commandRefusal &&
          stored.state === "sent",
        "Dispatch did not store exactly one refusal of the slash Send from the resumed session"
      );
      outcome = { ...outcome, reply: answers[0] };
    } else {
      requireCondition(
        stored.state === "failed" &&
          stored.error === registered.admissionRefusal &&
          stored.error.includes("/hooks") &&
          !stored.reply_id &&
          stored.write_receipt !== "written",
        "Dispatch did not store the plugin's admission refusal of the accepted Send"
      );
      const notice = page
        .locator(`[data-message-id="dispatch:${id}"]`)
        .getByTestId("agent-delivery-notice");
      await requireNotice(session, id, `Failed: ${stored.error}`);
      requireCondition(
        (await notice.filter({ hasText: /Waiting for the session|Not delivered:/ }).count()) === 0,
        "the refused Send still shows Waiting or Not delivered"
      );
      const screenshot = join(setup.evidence, "screenshots", `codex-${scenario}-${id}-failed.png`);
      await page.screenshot({ path: screenshot });
      outcome = { notice: await notice.textContent(), screenshot };
    }
    await setup.stopGroup(resume.owned, "SIGTERM");
    emit({
      kind: "scenario-complete",
      host: "codex",
      scenario,
      session,
      id,
      stoppedProcess: take.owned,
      resumedProcess: resume.owned,
      replyPosts: {
        requests: replies().filter((row) => row.phase === "request").length,
        dropped: replies().filter((row) => row.phase === "dropped").length,
        statuses: replies()
          .filter((row) => row.phase === "response")
          .map((row) => row.status),
        resumed: requests,
      },
      recoveryPasses: passes(),
      receipt: stored,
      ...outcome,
    });
  }
}
