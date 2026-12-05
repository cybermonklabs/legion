import { Database } from "bun:sqlite";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { until as waitFor } from "../../../packages/test-fixtures/src/wait";
import {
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

export interface HttpObservation {
  at: number;
  kind: "accept" | "recover" | "written" | "reply";
  // A dropped request was held, then answered 503 by the proxy and never forwarded.
  phase: "request" | "response" | "dropped";
  id: string;
  receipt: string | null;
  status?: number;
  // The code of Dispatch's refusal, on a response that is not 2xx.
  code?: string;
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
