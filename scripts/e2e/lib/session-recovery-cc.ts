import { join } from "node:path";
import { until as waitFor } from "../../../packages/test-fixtures/src/wait";
import { type HostProof, requireCondition, sendRowSelector } from "./session-recovery-host";

export async function claudeRecovery(
  proof: HostProof,
  selection: string,
  model: { held: (marker: string) => boolean; release: (marker: string) => void }
): Promise<void> {
  const { host, page, emit, latest, getThread } = proof;
  await proof.open();
  if (selection === "all") {
    const token = `recovery-${crypto.randomUUID()}`;
    const marker = `${token}-hold`;
    // Every written receipt the first process posts is held until it exits, then dropped, so
    // Dispatch can store the held Send's receipt only from the resumed process. The gate is armed
    // before the Send, since a host may post the receipt before the Send's request returns.
    const receipt = proof.arm("written", true, undefined, true);
    const first = await proof.send(`hold-evidence-${marker}. Reply ok.`);
    await waitFor("the Send's actual model step", () => model.held(marker));
    await waitFor(
      "the held Send's persisted native user row",
      () => proof.counts(marker).users === 1
    );
    await proof.stop("SIGTERM");
    proof.disarm(receipt);
    receipt.release.resolve();
    const beforeResume = await latest(first);
    requireCondition(
      beforeResume.write_receipt !== "written" && !beforeResume.written_at,
      "the held Send's written receipt was stored before its session stopped, so this run " +
        `cannot show that the resume stores it: ${JSON.stringify(beforeResume)}`
    );
    const stoppedToken = `recovery-${crypto.randomUUID()}`;
    const stopped = await proof.send(`${stoppedToken}. Reply ok.`);
    const resumedAt = Date.now();
    await proof.start(true);
    model.release(marker);
    await proof.once(first, marker);
    const written = await latest(first);
    requireCondition(
      Date.parse(written.written_at ?? "") >= resumedAt,
      `the held Send's written receipt was stored at ${written.written_at}, not after the resume ` +
        `began at ${new Date(resumedAt).toISOString()}`
    );
    await proof.once(stopped, stoppedToken);
    emit({
      kind: "scenario-complete",
      host,
      scenario: "held-model-step",
      id: first,
      whileStopped: stopped,
      beforeResume,
      firstProcessReceipt: receipt.id === undefined ? "none posted" : "held and dropped",
      resumedAt,
      written,
    });
  }
  const token = `recovery-rename-${crypto.randomUUID()}`;
  const id = await proof.send(`/rename ${token}`);
  await waitFor(
    "Claude's actual /rename reply to commit",
    async () => !!(await latest(id)).reply_id
  );
  const thread = await getThread(id);
  const reply = thread.replies.find(
    (row) => row.author.kind === "session" && row.author.id === proof.session
  );
  if (reply === undefined) throw new Error("the /rename reply is not from its addressed session");
  await page.getByText(reply.body, { exact: true }).waitFor();
  const metadata = {
    native: proof.counts(token),
    replyReportsNoOutput: reply.body === "/rename ran in this session and printed nothing.",
    replyReportsNotRun: reply.body.includes("was not run:"),
  };
  emit({
    kind: "command-reply-live",
    host,
    session: proof.session,
    id,
    ...metadata,
    receipt: await latest(id),
  });
  await proof.stop("SIGKILL");
  await waitFor("the listener to declare the /rename host gone", proof.gone);
  await page.reload();
  await page.getByText(reply.body, { exact: true }).waitFor();
  const after = await getThread(id);
  requireCondition(
    after.replies.some((row) => row.id === reply.id) && (await latest(id)).reply_id === reply.id,
    "the stored /rename reply disappeared after host death"
  );
  requireCondition(
    (await page
      .locator(sendRowSelector(id))
      .getByText(/Not delivered:/)
      .count()) === 0,
    "the answered /rename command became not delivered"
  );
  await page.screenshot({ path: join(proof.evidence, "screenshots", `cc-${id}-command-gone.png`) });
  emit({
    kind: "scenario-complete",
    host,
    scenario: "command-with-reply",
    id,
    ...metadata,
    receipt: await latest(id),
  });
}
