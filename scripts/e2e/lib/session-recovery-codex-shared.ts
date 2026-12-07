import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import type { Page } from "../../../packages/dispatch/node_modules/@playwright/test";
import { until as waitFor } from "../../../packages/test-fixtures/src/wait";
import {
  codexNativeQueue,
  codexUserRows,
  openCodexLiveView,
  refusedSend,
  type ServedCodexSession,
} from "./session-recovery-codex";
import {
  type HttpObservation,
  type OwnedProcess,
  type RecoverySurface,
  requireCondition,
  sendFromBrowser,
  sendRowSelector,
} from "./session-recovery-host";

/** The ready record of `packages/claude-envoy/tests/codex-shared-admission.ts`: a plain `codex`
 *  client's thread in the shared app server of the published Codex 0.173.0. `pid` and `start`
 *  name that app server, which runs the thread. */
export interface ServedSharedCodex extends ServedCodexSession {
  kind: "served-codex-shared-ready";
  capability: "trusted" | "untrusted" | "control";
  readyForced: boolean;
  version: string;
  installed: string;
  appServer: string[];
  pluginServer: OwnedProcess & { parent: number; standby: boolean };
  client: OwnedProcess;
  hooks: { event: string; trust: string; enabled: boolean }[];
  hookReview: number;
}

/** Runs `codex queue` for the fixture's thread with `text`, as Dispatch message `id`'s marked
 *  prompt when `id` is given, and resolves once Codex has stored it. */
export type SharedCodexQueue = (text: string, id?: string) => Promise<void>;

/** One `UserPromptSubmit` decision the fixture's hook wrapper recorded. */
interface Decision {
  marked: boolean;
  message: string | null;
  blocked: boolean;
}

/**
 * Step (8)(a): a person's plain Send from the live view of a thread of the shared app server, whose
 * plugin hooks are trusted, arrives once as the thread's user turn, Dispatch records it written and
 * sent, and the live view shows it with no Waiting, Not delivered or Failed notice. Then the Send's
 * marked prompt is queued a second time (`codex queue`), and the thread's rollout must still hold
 * one user row of it: the admission hook admitted the first prompt and blocked the second.
 *
 * `negativeControl` runs it as negative control (a), on a fixture whose `UserPromptSubmit` hook is
 * taken out and whose admission readiness answers ready: it must fail on the one-row assertion,
 * and when it finds one row it fails anyway, saying the control did not take the hook's
 * deduplication away.
 */
export async function codexSharedDelivered(
  surface: RecoverySurface,
  fixture: ServedSharedCodex,
  wire: readonly HttpObservation[],
  listener: string,
  queue: SharedCodexQueue,
  negativeControl: boolean
): Promise<void> {
  const { page, emit, latest } = surface;
  const { sessionId: session } = fixture;
  const scenario = negativeControl ? "shared-control-a" : "shared-trusted";
  requireCondition(
    fixture.version === "codex-cli 0.173.0",
    "the served shared Codex version changed"
  );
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
  await requireDelivered(page, token);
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
  await queue(body, id);
  await waitFor("Codex to take the second copy from its queue", () => {
    requireCondition(surface.alive(fixture), "the shared app server exited during the second copy");
    return codexNativeQueue(fixture.codexHome, session).items === 0;
  });
  // Codex runs one turn of a thread at a time and takes queued prompts in order: once the turn of
  // a prompt queued after the copy has ended, Codex has run or refused the copy.
  const after = `codex-shared-after-${crypto.randomUUID()}`;
  await queue(`${after}. Reply ok.`);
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
  const accepts = wire.filter(
    (row) => row.id === id && row.kind === "accept" && row.phase === "request"
  ).length;
  requireCondition(accepts === 1, `the plugin made ${accepts} accept requests for the Send`);
  const receipt = await latest(id);
  requireCondition(
    receipt.write_receipt === "written" && receipt.state === "sent",
    `the Send's attempt is ${receipt.state}, write receipt ${receipt.write_receipt}, after the second copy`
  );
  await requireDelivered(page, token);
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
 * Step (8)(b): with the plugin's `UserPromptSubmit` hook not trusted, a person's plain Send to a
 * thread of the shared app server is refused at once while the app server lives (`refusedSend`).
 * Negative control (b) runs it on a fixture whose admission readiness answers ready, where the
 * plugin queues the Send and the case fails on its first assertion.
 */
export async function codexSharedRefused(
  surface: RecoverySurface,
  fixture: ServedSharedCodex,
  wire: readonly HttpObservation[],
  listener: string
): Promise<void> {
  requireCondition(
    fixture.version === "codex-cli 0.173.0",
    "the served shared Codex version changed"
  );
  await refusedSend(
    surface,
    fixture,
    wire,
    listener,
    "codex-shared",
    fixture.readyForced ? "shared-control-b" : "shared-untrusted"
  );
}

// The live view shows the person the Send once, as delivered. It draws a Send its session's own
// stream carries as that conversation row, with no notice, and a Send the stream does not carry as
// the stored message with its receipt's notice ("Delivered to the session's conversation.").
// Either way, no Waiting, Not delivered or Failed notice may remain.
async function requireDelivered(page: Page, token: string): Promise<void> {
  await waitFor("one visible Send that the live view shows as delivered", async () => {
    const row = page.getByTestId("agent-message-user").filter({ hasText: token });
    return (
      (await row.count()) === 1 &&
      (await row.getByText(/Not delivered:|Failed:|Waiting for the session to confirm/).count()) ===
        0
    );
  });
}

// Whether the rollout holds a user row with `token` and, after it, the end of a turn.
function turnEnded(transcriptPath: string, token: string): boolean {
  const rows = readFileSync(transcriptPath, "utf8")
    .split("\n")
    .slice(0, -1)
    .filter(Boolean)
    .map((line) => JSON.parse(line));
  const asked = rows.findIndex(
    (row) =>
      row.type === "response_item" &&
      row.payload?.role === "user" &&
      JSON.stringify(row.payload).includes(token)
  );
  return asked >= 0 && rows.slice(asked + 1).some((row) => row.payload?.type === "task_complete");
}

function decisions(file: string): Decision[] {
  return existsSync(file)
    ? readFileSync(file, "utf8")
        .split("\n")
        .filter(Boolean)
        .map((line) => JSON.parse(line) as Decision)
    : [];
}
