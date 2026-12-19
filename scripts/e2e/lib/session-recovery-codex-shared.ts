import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { completeLines } from "../../../packages/test-fixtures/src/transcript-lines";
import { span, until as waitFor } from "../../../packages/test-fixtures/src/wait";
import {
  answersTo,
  codexNativeQueue,
  codexUserRows,
  isCodexUserRow,
  openCodexLiveView,
  refusedSend,
  replyPosts,
  requests,
  requireOneRefusedReply,
  type ServedCodexSession,
} from "./session-recovery-codex";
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
  requireDelivered,
  requireStoredCommandRefusal,
  type Stored,
  sendFromBrowser,
  sendRowSelector,
} from "./session-recovery-host";

/** What the fixture's ready and resumed records name of the thread: `pid` and `start` name the
 *  app server that runs it, and `appServer` that app server's arguments. */
interface SharedCodexThread extends OwnedProcess {
  appServer: string[];
  pluginServer: OwnedProcess & { parent: number; standby: boolean };
  client: OwnedProcess;
  hooks: { event: string; trust: string; enabled: boolean }[];
  hookReview: number;
}

/** The ready record of `packages/claude-envoy/tests/codex-shared-admission.ts`: a plain `codex`
 *  client's thread in the shared app server of the published Codex 0.173.0. */
export interface ServedSharedCodex extends ServedCodexSession, SharedCodexThread {
  kind: "served-codex-shared-ready";
  capability: "trusted" | "untrusted" | "control";
  readyForced: boolean;
  version: string;
  installed: string;
  // The plugin's own texts: its reply to a `/` Send, and its refusal of a Send its admission hook
  // cannot admit.
  commandRefusal: string;
  admissionRefusal: string;
}

/** The fixture's answer to `end`: each process of the shared app server it ended. */
export interface SharedCodexEnded {
  kind: "served-codex-app-server-ended";
  processes: (OwnedProcess & { role: string })[];
}

/** The fixture's answer to `resume`. `pid` and `start` name the new app server, which runs the
 *  thread now. */
export interface SharedCodexResumed extends SharedCodexThread {
  kind: "served-codex-resumed";
  admission: "trusted" | "untrusted";
  transcriptPaths: string[];
}

/** What a case asks of the shared fixture. */
export interface SharedCodexHost {
  // Runs `codex queue` for the fixture's thread with `text`, as Dispatch message `id`'s marked
  // prompt when `id` is given, and resolves once Codex has stored it.
  queue: (text: string, id?: string) => Promise<void>;
  end: () => Promise<SharedCodexEnded>;
  resume: (admission: "trusted" | "untrusted") => Promise<SharedCodexResumed>;
}

export interface SharedCodexRecoverySetup extends RecoverySurface {
  listener: string;
  heartbeatMs: number;
  // How long after the app server's end (or the resume, for a reply the resumed plugin owes) the
  // Send's outcome must be stored and shown.
  boundMs: number;
  // `drop` defaults to true for a reply and to false for an accept.
  arm: (kind: Gate["kind"], drop?: boolean) => Gate;
  holdAnswer: (kind: AnswerHold["kind"]) => AnswerHold;
}

export const SHARED_CODEX_RECOVERY_CASES = [
  "accept-never",
  "before-bound",
  "slash-never",
  "recovery-slash",
  "recovery-untrusted",
] as const;
export type SharedCodexRecoveryCase = (typeof SHARED_CODEX_RECOVERY_CASES)[number];

/** One `UserPromptSubmit` decision the fixture's hook wrapper recorded. */
interface Decision {
  marked: boolean;
  message: string | null;
  blocked: boolean;
}

/**
 * `shared-trusted`: a person's plain Send from the live view of a thread of the shared app server,
 * whose plugin hooks are trusted, arrives once as the thread's user turn, Dispatch records it
 * written and sent, and the live view shows it with no Waiting, Not delivered or Failed notice.
 * Then the Send's marked prompt is queued a second time (`codex queue`), and the thread's rollout
 * must still hold one user row of it: the admission hook admitted the first prompt and blocked the
 * second.
 *
 * On a `control` fixture, whose `UserPromptSubmit` hook is taken out and whose admission readiness
 * answers ready, it runs as the negative control `codex-shared-control-a`: it must fail on the
 * one-row assertion, and when it finds one row it fails anyway, saying the control did not take
 * the hook's deduplication away.
 */
export async function codexSharedDelivered(
  surface: RecoverySurface,
  fixture: ServedSharedCodex,
  wire: readonly HttpObservation[],
  listener: string,
  host: SharedCodexHost
): Promise<void> {
  const { page, emit, latest } = surface;
  const { sessionId: session } = fixture;
  const negativeControl = fixture.capability === "control";
  const scenario = negativeControl ? "shared-control-a" : "shared-trusted";
  await openCodexLiveView(surface, fixture, listener, scenario);
  const token = `codex-shared-${crypto.randomUUID()}`;
  const sentAt = Date.now();
  const id = await sendFromBrowser(surface, "codex-shared", session, `${token}. Reply ok.`);
  await waitFor("the shared thread's written receipt of the Send", async () => {
    requireCondition(
      surface.alive(fixture),
      `the shared app server ${fixture.pid} exited before the Send was written`
    );
    const attempt = await latest(id);
    requireCondition(
      attempt.state !== "failed",
      `Dispatch stored the ${scenario} Send as failed: ${attempt.error}`
    );
    return attempt.write_receipt === "written" && attempt.state === "sent";
  });
  const writtenAfterMs = Date.now() - sentAt;
  const firstRows = codexUserRows(fixture.transcriptPath, id);
  requireCondition(
    firstRows === 1,
    `the Send became ${firstRows} user rows in the thread's rollout, not 1`
  );
  await requireDelivered(page, token, "one visible Send that the live view shows as delivered");
  await waitFor("the shared thread's consumer to acknowledge the Send's frame", () =>
    surface.drained(session)
  );
  const writtenScreenshot = join(
    surface.evidence,
    "screenshots",
    `codex-shared-${scenario}-${id}-written.png`
  );
  await page.screenshot({ path: writtenScreenshot });

  // The same Send's marked prompt, offered again as a second `codex queue` of it.
  const { body } = (await surface.getThread(id)).message;
  await host.queue(body, id);
  await waitFor("Codex to take the second copy from its queue", () => {
    requireCondition(surface.alive(fixture), "the shared app server exited during the second copy");
    return codexNativeQueue(fixture.codexHome, session).items === 0;
  });
  // Codex runs one turn of a thread at a time and takes queued prompts in order: once the turn of
  // a prompt queued after the copy has ended, Codex has run or refused the copy.
  const after = `codex-shared-after-${crypto.randomUUID()}`;
  await host.queue(`${after}. Reply ok.`);
  await waitFor("the turn of the prompt queued after the copy to end", () => {
    requireCondition(surface.alive(fixture), "the shared app server exited during the second copy");
    return turnEnded(fixture.transcriptPath, after);
  });
  const rows = codexUserRows(fixture.transcriptPath, id);
  requireCondition(
    rows === 1,
    `the Send became ${rows} user rows in the thread's rollout once its marked prompt was queued a second time, not 1`
  );
  if (negativeControl)
    throw new Error(
      "negative control (a) found one user row of the Send queued twice with the plugin's UserPromptSubmit hook taken out: the control did not take the hook's deduplication away"
    );
  const decided = decisions(fixture.decisions).filter((row) => row.message === id);
  requireCondition(
    decided.length === 2 && decided[0]?.blocked === false && decided[1]?.blocked === true,
    `the admission hook decided the Send's two prompts ${JSON.stringify(decided)}, not admitted then blocked`
  );
  const accepts = requests(wire, id, "accept");
  requireCondition(accepts === 1, `the plugin made ${accepts} accept requests for the Send`);
  const receipt = await latest(id);
  requireCondition(
    receipt.write_receipt === "written" && receipt.state === "sent",
    `the Send's attempt is ${receipt.state}, write receipt ${receipt.write_receipt}, after the second copy`
  );
  await requireDelivered(page, token, "one visible Send that the live view shows as delivered");
  const notices = await page
    .locator(sendRowSelector(id))
    .getByTestId("agent-delivery-notice")
    .allTextContents();
  const screenshot = join(
    surface.evidence,
    "screenshots",
    `codex-shared-${scenario}-${id}-copied.png`
  );
  await page.screenshot({ path: screenshot });
  requireCondition(surface.alive(fixture), "the shared app server exited during the browser proof");
  emit({
    kind: "scenario-complete",
    host: "codex-shared",
    scenario,
    session,
    id,
    pid: fixture.pid,
    start: fixture.start,
    appServerAlive: surface.alive(fixture),
    pluginServer: fixture.pluginServer,
    writtenAfterMs,
    accepts,
    nativeUserRows: firstRows,
    nativeUserRowsAfterCopy: rows,
    decisions: decided,
    receipt,
    notices,
    writtenScreenshot,
    screenshot,
    fixtureEvidence: fixture.evidence,
  });
}

/**
 * `shared-untrusted`: with the plugin's `UserPromptSubmit` hook not trusted, a person's plain Send
 * to a thread of the shared app server is refused at once while the app server lives
 * (`refusedSend`). The negative control `codex-shared-control-b` runs it on a fixture whose
 * admission readiness answers ready, where the plugin queues the Send and the case fails on its
 * first assertion.
 */
export async function codexSharedRefused(
  surface: RecoverySurface,
  fixture: ServedSharedCodex,
  wire: readonly HttpObservation[],
  listener: string
): Promise<void> {
  await refusedSend(
    surface,
    fixture,
    wire,
    listener,
    "codex-shared",
    fixture.readyForced ? "shared-control-b" : "shared-untrusted"
  );
}

/**
 * The five cases that end the app server: the shared app server that runs the thread ends while a
 * person's Send is in flight, with the driver's proxy holding the Send's accept or its refusal
 * reply (`endInFlight`), and the plugin's recovery must leave the person told what became of it.
 * Each case copies the assertions of the case its name names:
 *
 * - `accept-never`: nothing resumes the app server. Within the bound Dispatch stores the Send
 *   unconfirmed, and the live view says it did not reach the agent and may still arrive.
 * - `before-bound`: the app server is resumed at once. The Send arrives once as the thread's
 *   user turn, written, and the live view never shows it not delivered.
 * - `slash-never`: a `/` Send, whose accept's answer the proxy holds until the plugin server's
 *   recovery pass meets it (the open-accept-recovery step, `openAcceptRecovery`) and whose
 *   refusal reply is held and dropped, and nothing resumes the app server. The person is told
 *   within the bound, as in `accept-never`.
 * - `recovery-slash`: `slash-never`, then the app server is resumed. The resumed plugin posts the
 *   refusal once, and Dispatch stores it as the thread's answer.
 * - `recovery-untrusted`: `accept-never`, but the app server is resumed with the plugin's
 *   `UserPromptSubmit` hook no longer trusted. Dispatch stores the plugin's admission refusal,
 *   posted once, and the live view shows it with the `/hooks` step.
 *
 * Every outcome the person waits for must come within the bound (`withinBound`): past it, the case
 * records what the Send shows and fails.
 */
export async function codexSharedRecovery(
  scenario: SharedCodexRecoveryCase,
  setup: SharedCodexRecoverySetup,
  fixture: ServedSharedCodex,
  host: SharedCodexHost,
  wire: readonly HttpObservation[]
): Promise<void> {
  requireCondition(
    fixture.capability === "trusted" && !fixture.readyForced,
    `the ${scenario} case runs on a trusted fixture`
  );
  const name = `shared-${scenario}`;
  const sent = await endInFlight(
    setup,
    fixture,
    host,
    wire,
    name,
    scenario === "slash-never" || scenario === "recovery-slash" ? "reply" : "accept"
  );
  const { page, latest } = setup;
  const { sessionId: session } = fixture;
  const { id } = sent;
  const sinceEnd = {
    scenario: name,
    session,
    id,
    since: sent.endedAt,
    from: "the app server's end",
  };
  if (scenario === "accept-never" || scenario === "slash-never") {
    const expiry = await requireExpiry(setup, fixture, sinceEnd);
    const rows = codexUserRows(fixture.transcriptPath, id);
    requireCondition(rows === 0, `the Send became ${rows} user rows with no app server to run it`);
    const recovers = requests(wire, id, "recover");
    requireCondition(recovers === 0, `Dispatch was asked ${recovers} times to recover the Send`);
    const answers = await answersTo(setup, id);
    requireCondition(answers.length === 0, "Dispatch stored an answer to the Send");
    const replies = replyPosts(wire, id);
    if (scenario === "slash-never")
      requireCondition(
        replies.length === 2 &&
          replies.some((row) => row.phase === "request") &&
          replies.some((row) => row.phase === "dropped"),
        `the Send's reply posts are ${JSON.stringify(replies)}, not the one dropped refusal`
      );
    complete(setup, fixture, name, sent, {
      accepts: requests(wire, id, "accept"),
      recovers,
      replyPosts: replies.map(({ phase, status }) => ({ phase, status })),
      nativeUserRows: rows,
      ...expiry,
    });
    return;
  }

  if (scenario === "before-bound") {
    // Any Not delivered notice the Send's row shows from now on fails the case. The next page
    // load drops the observer.
    await page.evaluate((selector) => {
      const state = window as Window & { recoveryExpired?: boolean };
      state.recoveryExpired = false;
      new MutationObserver(() => {
        if (document.querySelector(selector)?.textContent?.includes("Not delivered:"))
          state.recoveryExpired = true;
      }).observe(document.body, { childList: true, subtree: true, characterData: true });
    }, sendRowSelector(id));
    const resumeFrom = wire.length;
    const resumed = await resume(host, "trusted");
    const resumedAfterMs = Date.now() - sent.endedAt;
    const paths = [fixture.transcriptPath, ...resumed.transcriptPaths];
    await withinBound(
      setup,
      sinceEnd,
      "the Send's one user row in the resumed thread and its written receipt",
      async () => {
        requireCondition(setup.alive(resumed), `the resumed app server ${resumed.pid} exited`);
        const rows = userRows(paths, id);
        requireCondition(rows <= 1, `the Send became ${rows} user rows in the resumed thread`);
        const attempt = await latest(id);
        return rows === 1 && attempt.write_receipt === "written" && attempt.state === "sent"
          ? attempt
          : undefined;
      }
    );
    const writtenAfterMs = Date.now() - sent.endedAt;
    await waitFor("the resumed thread's consumer to acknowledge every pending frame", () =>
      setup.drained(session)
    );
    await requireDelivered(
      page,
      sent.token,
      "one visible Send that the live view shows as delivered"
    );
    const sawExpired = await page.evaluate(
      () => (window as Window & { recoveryExpired?: boolean }).recoveryExpired
    );
    requireCondition(!sawExpired, "the resume before the bound showed the Send not delivered");
    const settled = await settledRequests(setup, wire, id, resumeFrom);
    const receipt = await latest(id);
    requireWrittenWithoutReply(wire, id, receipt, await answersTo(setup, id));
    const rows = userRows(paths, id);
    requireCondition(rows === 1, `the Send became ${rows} user rows in the resumed thread`);
    const screenshot = join(
      setup.evidence,
      "screenshots",
      `codex-shared-${name}-${id}-written.png`
    );
    await page.screenshot({ path: screenshot });
    complete(setup, fixture, name, sent, {
      resumed: resumedProcesses(resumed),
      resumedAfterMs,
      writtenAfterMs,
      nativeUserRows: rows,
      accepts: requests(wire, id, "accept"),
      recovers: settled.recovers,
      replyPosts: settled.replies,
      receipt,
      screenshot,
    });
    return;
  }

  if (scenario === "recovery-slash") {
    // Before the resume, the Send's only reply post is the original thread frame's refusal, which
    // the proxy held and dropped (`endInFlight`).
    requireOneRefusedReply(wire, id, "the original thread frame's refusal of the slash Send");
    const expiry = await requireExpiry(setup, fixture, sinceEnd);
    const resumeFrom = wire.length;
    const resumedAt = Date.now();
    const resumed = await resume(host, "trusted");
    await withinBound(
      setup,
      { ...sinceEnd, since: resumedAt, from: "the resume" },
      "Dispatch's answer to the resumed plugin's refusal reply",
      () => replyPosts(wire.slice(resumeFrom), id).find((row) => row.phase === "response")
    );
    await waitFor("the resumed thread's consumer to acknowledge every pending frame", () =>
      setup.drained(session)
    );
    const settled = await settledRequests(setup, wire, id, resumeFrom);
    requireCondition(
      settled.posted === 1,
      `the resumed plugin posted ${settled.posted} refusal replies, not 1`
    );
    requireOneRefusedReply(
      wire.slice(resumeFrom),
      id,
      "the resumed thread's refusal of the slash Send"
    );
    const stored = await latest(id);
    const answers = await answersTo(setup, id);
    const [answer] = answers;
    requireCondition(
      answers.length === 1 &&
        answer !== undefined &&
        stored.reply_id === answer.id &&
        answer.author.kind === "session" &&
        answer.author.id === session &&
        answer.body === fixture.commandRefusal &&
        stored.state === "sent" &&
        !stored.write_receipt_expired_at,
      `Dispatch did not store exactly one refusal of the slash Send from the resumed thread: ${JSON.stringify({ stored, answers })}`
    );
    await requireStoredCommandRefusal(setup, session, id);
    const rows = userRows([fixture.transcriptPath, ...resumed.transcriptPaths], id);
    requireCondition(rows === 0, `the refused slash Send became ${rows} user rows`);
    // As a person coming back to the thread's live view.
    await page.goto(`${setup.dispatch}/agents/${session}/live`);
    await page.getByText(fixture.commandRefusal).first().waitFor();
    const screenshot = join(
      setup.evidence,
      "screenshots",
      `codex-shared-${name}-${id}-answered.png`
    );
    await page.screenshot({ path: screenshot });
    complete(setup, fixture, name, sent, {
      ...expiry,
      resumed: resumedProcesses(resumed),
      replyPosts: settled.replies,
      recovers: settled.recovers,
      receipt: stored,
      reply: answers[0],
      nativeUserRows: rows,
      screenshot,
    });
    return;
  }

  const resumeFrom = wire.length;
  const resumed = await resume(host, "untrusted");
  const stored = await withinBound(
    setup,
    sinceEnd,
    "the plugin's admission refusal of the accepted Send",
    async () => {
      requireCondition(setup.alive(resumed), `the resumed app server ${resumed.pid} exited`);
      const attempt = await latest(id);
      return attempt.state === "failed" && !attempt.write_receipt_expired_at ? attempt : undefined;
    }
  );
  const refusedAfterMs = Date.now() - sent.endedAt;
  // The fixture took the hook's trust away before the resume, and checked Codex resolved it so.
  const admissionHook = resumed.hooks.filter((hook) => hook.event === "userPromptSubmit");
  requireCondition(
    admissionHook.length === 1 && admissionHook[0]?.trust === "untrusted",
    `the resumed app server resolved the plugin's UserPromptSubmit hook as ${JSON.stringify(admissionHook)}`
  );
  requireCondition(
    stored.error === fixture.admissionRefusal &&
      stored.error.includes("/hooks") &&
      !stored.reply_id &&
      stored.write_receipt !== "written",
    `Dispatch stored ${JSON.stringify(stored)}, not the plugin's admission refusal of the accepted Send`
  );
  const notice = page.locator(sendRowSelector(id)).getByTestId("agent-delivery-notice");
  await notice.filter({ hasText: `Failed: ${stored.error}` }).waitFor();
  requireCondition(
    (await notice.filter({ hasText: /Waiting for the session|Not delivered:/ }).count()) === 0,
    "the refused Send still shows Waiting or Not delivered"
  );
  await waitFor("the resumed thread's consumer to acknowledge every pending frame", () =>
    setup.drained(session)
  );
  const settled = await settledRequests(setup, wire, id, resumeFrom);
  requireCondition(
    settled.posted === 1,
    `the resumed plugin posted ${settled.posted} refusal replies, not 1`
  );
  const rows = userRows([fixture.transcriptPath, ...resumed.transcriptPaths], id);
  requireCondition(rows === 0, `the refused Send became ${rows} user rows`);
  const screenshot = join(setup.evidence, "screenshots", `codex-shared-${name}-${id}-failed.png`);
  await page.screenshot({ path: screenshot });
  complete(setup, fixture, name, sent, {
    resumed: resumedProcesses(resumed),
    hooks: resumed.hooks,
    hookReview: resumed.hookReview,
    refusedAfterMs,
    replyPosts: settled.replies,
    recovers: settled.recovers,
    receipt: stored,
    notice: await notice.allTextContents(),
    nativeUserRows: rows,
    screenshot,
  });
}

// A Send in flight when the shared app server ended, once its held request was let go.
interface InFlight {
  id: string;
  token: string;
  ended: SharedCodexEnded;
  endedAt: number;
  // Dispatch's attempt once the held request was let go.
  accepted: Attempt;
}

// Sends from the thread's live view while the proxy holds the Send's `held` request: its accept,
// or the refusal reply of a `/` Send, which the thread refuses. A `/` Send runs the
// open-accept-recovery step first (`openAcceptRecovery`): the plugin server's heartbeat pass meets
// the held answer of its accept. With the request held, the shared app server ends; then the
// request goes on. An accept is forwarded, so Dispatch commits it after the end; a reply is
// answered 503 unforwarded, so Dispatch never stores it. Before the end (a held reply's accept has
// committed) and after it, Dispatch must hold the Send accepted as a user turn, with no native
// write or reply, and the thread's rollout no user row of it.
async function endInFlight(
  setup: SharedCodexRecoverySetup,
  fixture: ServedSharedCodex,
  host: SharedCodexHost,
  wire: readonly HttpObservation[],
  scenario: string,
  held: "accept" | "reply"
): Promise<InFlight> {
  await openCodexLiveView(setup, fixture, setup.listener, scenario);
  const token = `codex-shared-${crypto.randomUUID()}`;
  const body = held === "reply" ? `/unknown-${token}` : `${token}. Reply ok.`;
  const gate = setup.arm(held);
  const accept = held === "reply" ? setup.holdAnswer("accept") : undefined;
  const id = await sendFromBrowser(setup, "codex-shared", fixture.sessionId, body);
  if (accept !== undefined)
    await openAcceptRecovery({
      surface: setup,
      wire,
      heartbeatMs: setup.heartbeatMs,
      host: "codex-shared",
      scenario,
      id,
      hold: accept,
      lines: (key) => pluginStderrLines(fixture.evidence, key),
      // A card of the Send is a user row of the thread that names its body, not its id.
      reached: () => {
        const rows = codexUserRows(fixture.transcriptPath, id);
        return { users: rows, cards: codexUserRows(fixture.transcriptPath, token) - rows };
      },
      sound: () =>
        requireCondition(
          setup.alive(fixture),
          `the shared app server ${fixture.pid} exited during the open-accept-recovery step`
        ),
      meets: true,
    });
  await waitFor(`the held ${held} of the ${scenario} Send`, () => {
    requireCondition(
      setup.alive(fixture),
      `the shared app server ${fixture.pid} exited before the Send's ${held} was held`
    );
    return gate.id !== undefined;
  });
  requireCondition(gate.id === id, `the proxy held another message's ${held}`);
  if (held === "reply") await requireUnanswered(setup, fixture, id, "before the app server's end");
  const ended = await host.end();
  const endedAt = Date.now();
  requireCondition(
    ended.kind === "served-codex-app-server-ended" &&
      ended.processes.some((row) => row.pid === fixture.pid && row.start === fixture.start),
    `the fixture did not end the shared app server ${fixture.pid}: ${JSON.stringify(ended)}`
  );
  setup.emit({ kind: "shared-app-server-ended", scenario, id, processes: ended.processes });
  gate.release.resolve();
  if (held === "accept")
    await waitFor(
      "the held accept to commit after the app server's end",
      async () => (await setup.latest(id)).accepted_as === "user_turn"
    );
  else
    await waitFor("the proxy to answer the held refusal unforwarded", () =>
      replyPosts(wire, id).some((row) => row.phase === "dropped")
    );
  const accepted = await requireUnanswered(setup, fixture, id, "after the app server's end");
  return { id, token, ended, endedAt, accepted };
}

async function requireUnanswered(
  setup: SharedCodexRecoverySetup,
  fixture: ServedSharedCodex,
  id: string,
  when: string
): Promise<Attempt> {
  const attempt = await setup.latest(id);
  const rows = codexUserRows(fixture.transcriptPath, id);
  requireCondition(
    attempt.accepted_as === "user_turn" &&
      attempt.write_receipt !== "written" &&
      !attempt.written_at &&
      !attempt.reply_id &&
      rows === 0,
    `invalid premise ${when}: Dispatch holds the Send accepted as ${attempt.accepted_as ?? "nothing"}, write receipt ${attempt.write_receipt ?? "none"}, reply ${attempt.reply_id ?? "none"}, with ${rows} user rows`
  );
  return attempt;
}

// A bounded wait of a case: its Send, and when its bound started and from what.
interface Bound {
  scenario: string;
  session: string;
  id: string;
  since: number;
  from: string;
}

// Waits for `probe` to answer while `boundMs` since `bound.since` has not passed. Past it, the
// case records what the person is shown, Dispatch's stored attempt and the Send's row in the open
// live view with a screenshot (`send-after-bound`), and fails.
async function withinBound<T>(
  setup: SharedCodexRecoverySetup,
  bound: Bound,
  what: string,
  probe: () => T | undefined | Promise<T | undefined>
): Promise<T> {
  const value = await waitFor(what, async () => {
    const answer = await probe();
    if (answer !== undefined) return { answer };
    if (Date.now() - bound.since <= setup.boundMs) return undefined;
    const attempt = await setup.latest(bound.id);
    const row = setup.page.locator(sendRowSelector(bound.id));
    const notices = await row.getByTestId("agent-delivery-notice").allTextContents();
    const screenshot = join(
      setup.evidence,
      "screenshots",
      `codex-shared-${bound.scenario}-${bound.id}-after-bound.png`
    );
    await setup.page.screenshot({ path: screenshot });
    setup.emit({
      kind: "send-after-bound",
      host: "codex-shared",
      scenario: bound.scenario,
      session: bound.session,
      id: bound.id,
      waitingFor: what,
      boundMs: setup.boundMs,
      from: bound.from,
      attempt,
      notices,
      row: await row.allInnerTexts(),
      screenshot,
    });
    throw new Error(
      `${what} did not come within ${setup.boundMs} ms of ${bound.from}: Dispatch holds the Send ${attempt.state}, accepted as ${attempt.accepted_as ?? "nothing"}, write receipt ${attempt.write_receipt ?? "none"}, and its row in the live view shows ${JSON.stringify(notices)}; see ${screenshot}`
    );
  });
  return value.answer;
}

// Dispatch's own expiry of a Send nothing resumed, within the bound: the attempt unconfirmed with
// `write_receipt_expired_at`, and the open live view's notice that the Send did not reach the
// agent and may still arrive if the session resumes, with its composer still usable. The thread is
// then gone at the listener: nothing started its app server again.
async function requireExpiry(
  setup: SharedCodexRecoverySetup,
  fixture: ServedSharedCodex,
  bound: Bound
) {
  const { page } = setup;
  const expired = await withinBound(
    setup,
    bound,
    "Dispatch's unconfirmed outcome of the Send",
    async () => {
      const attempt = await setup.latest(bound.id);
      return attempt.write_receipt === "unconfirmed" && attempt.write_receipt_expired_at
        ? attempt
        : undefined;
    }
  );
  const unconfirmedAfterMs = Date.now() - bound.since;
  const notice = page
    .locator(sendRowSelector(bound.id))
    .getByTestId("agent-delivery-notice")
    .filter({ hasText: /Not delivered:.*may still arrive if the session resumes/s });
  await withinBound(
    setup,
    bound,
    "the live view's notice that the Send was not delivered",
    async () => ((await notice.count()) > 0 ? true : undefined)
  );
  const noticeAfterMs = Date.now() - bound.since;
  requireCondition(
    await page.getByTestId("agent-composer").locator("textarea").isEditable(),
    "expiry suppressed the new-message composer"
  );
  const registry = await fetch(
    `${setup.listener}/v1/registry/${fixture.sessionId}?include=unresponsive`
  );
  requireCondition(
    registry.status === 404 && (await registry.json()).state === "gone",
    `the listener reads the thread ${registry.status}, not gone, after its app server ended`
  );
  const deadlineScreenshot = join(
    setup.evidence,
    "screenshots",
    `codex-shared-${bound.scenario}-${bound.id}-deadline.png`
  );
  await page.screenshot({ path: deadlineScreenshot });
  return {
    expired,
    unconfirmedAfterMs,
    noticeAfterMs,
    notice: await notice.first().textContent(),
    deadlineScreenshot,
  };
}

async function resume(
  host: SharedCodexHost,
  admission: "trusted" | "untrusted"
): Promise<SharedCodexResumed> {
  const resumed = await host.resume(admission);
  requireCondition(
    resumed.kind === "served-codex-resumed" && resumed.admission === admission,
    `the fixture did not resume the thread: ${JSON.stringify(resumed)}`
  );
  return resumed;
}

function resumedProcesses(resumed: SharedCodexResumed) {
  return {
    pid: resumed.pid,
    start: resumed.start,
    pluginServer: resumed.pluginServer,
    client: resumed.client,
  };
}

// The resumed plugin's requests about the Send since `from`, once five heartbeats' recovery passes
// have run after its outcome: it may have asked `/recover` at most twice, once from its recovery
// pass and once from the redelivered frame, posted at most one reply, and must ask and post
// nothing more in those heartbeats.
async function settledRequests(
  setup: SharedCodexRecoverySetup,
  wire: readonly HttpObservation[],
  id: string,
  from: number
): Promise<{ recovers: number; posted: number; replies: { phase: string; status?: number }[] }> {
  const read = () => {
    const since = wire.slice(from);
    const replies = replyPosts(since, id);
    return {
      recovers: requests(since, id, "recover"),
      replies: replies.map(({ phase, status }) => ({
        phase,
        ...(status === undefined ? {} : { status }),
      })),
      posted: replies.filter((row) => row.phase === "request").length,
    };
  };
  const settled = read();
  await span(
    5 * setup.heartbeatMs,
    "a heartbeat's recovery pass that asks Dispatch nothing and posts nothing leaves no event to wait for"
  );
  const total = read();
  requireCondition(
    total.recovers === settled.recovers && total.posted === settled.posted,
    `the resumed plugin asked /recover ${settled.recovers} times and posted ${settled.posted} replies before five heartbeats, ${total.recovers} and ${total.posted} after`
  );
  requireCondition(
    total.recovers <= 2,
    `the resumed plugin asked /recover ${total.recovers} times, more than once from its recovery pass and once from the redelivered frame`
  );
  const statuses = total.replies.filter((row) => row.phase === "response");
  requireCondition(
    total.posted <= 1 && statuses.every((row) => row.status !== undefined && row.status < 300),
    `the resumed plugin posted ${total.posted} replies, answered ${JSON.stringify(statuses)}`
  );
  return total;
}

/**
 * `shared-before-bound`'s verdict once the resumed plugin's requests have settled: Dispatch holds
 * the Send written and sent, with no reply POST and no stored reply.
 */
export function requireWrittenWithoutReply(
  wire: readonly HttpObservation[],
  id: string,
  stored: Attempt,
  answers: readonly Stored[]
): void {
  const posted = replyPosts(wire, id).filter((row) => row.phase === "request").length;
  requireCondition(
    posted === 0 && !stored.reply_id && answers.length === 0,
    `the written Send was also answered: ${JSON.stringify({ posted, reply_id: stored.reply_id, answers })}`
  );
  requireCondition(
    stored.write_receipt === "written" && stored.state === "sent",
    `Dispatch holds ${JSON.stringify(stored)}, not the Send written and sent`
  );
}

function complete(
  setup: SharedCodexRecoverySetup,
  fixture: ServedSharedCodex,
  scenario: string,
  sent: InFlight,
  outcome: Record<string, unknown>
): void {
  setup.emit({
    kind: "scenario-complete",
    host: "codex-shared",
    scenario,
    session: fixture.sessionId,
    id: sent.id,
    // The app server that ended.
    pid: fixture.pid,
    start: fixture.start,
    ended: sent.ended.processes,
    accepted: sent.accepted,
    ...outcome,
    fixtureEvidence: fixture.evidence,
  });
}

// The Send's user rows across the thread's rollouts.
function userRows(paths: readonly string[], id: string): number {
  let rows = 0;
  for (const path of new Set(paths)) rows += codexUserRows(path, id);
  return rows;
}

// Whether the rollout holds a user row with `token` and, after it, the end of a turn.
function turnEnded(transcriptPath: string, token: string): boolean {
  const rows = completeLines(readFileSync(transcriptPath, "utf8")).map((line) => JSON.parse(line));
  const asked = rows.findIndex((row) => isCodexUserRow(row, token));
  return asked >= 0 && rows.slice(asked + 1).some((row) => row.payload?.type === "task_complete");
}

// What the plugin servers' stderr says of the recovery steps of the attempt `key`: the fixture
// copies each plugin process's stderr lines to `plugin-stderr/<pid>.log` under its evidence, as
// they are written. Codex's own log database (`logs_2.sqlite` in the Codex home) keeps them too,
// but commits its rows in batches, too late to read while an accept is held.
function pluginStderrLines(evidence: string, key: string): RecoveryLines {
  const directory = join(evidence, "plugin-stderr");
  const said: RecoveryLines = {};
  if (!existsSync(directory)) return said;
  for (const name of readdirSync(directory)) {
    const file = join(directory, name);
    for (const line of completeLines(readFileSync(file, "utf8"))) {
      const step = channelRecoveryStep(line, key);
      if (step !== undefined) said[step] ??= file;
    }
  }
  return said;
}

function decisions(file: string): Decision[] {
  return existsSync(file)
    ? readFileSync(file, "utf8")
        .split("\n")
        .filter(Boolean)
        .map((line) => JSON.parse(line) as Decision)
    : [];
}
