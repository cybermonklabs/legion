import { readFileSync } from "node:fs";
import { join } from "node:path";
import { until as waitFor } from "../../../packages/test-fixtures/src/wait";
import { type HostProof, requireCondition } from "./session-recovery-host";

export async function piRecovery(proof: HostProof, selection: string): Promise<void> {
  const { host, page, emit, latest, getThread } = proof;
  await proof.open();
  if (selection === "all") {
    const token = `recovery-${crypto.randomUUID()}`;
    const id = await proof.send(`/unknown-${token}. Reply ok.`);
    await proof.once(id, token);
    await waitFor("the unknown slash prompt's completed native assistant turn", () =>
      proof.transcriptFiles().some((file) => {
        const entries = readFileSync(file, "utf8")
          .split("\n")
          .slice(0, -1)
          .map((line) => JSON.parse(line));
        const user = entries.findIndex(
          (row) => row.type === "message" && row.message?.role === "user" && row.message.tag === id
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
      })
    );
    const completedAtRegistration = await proof.lastSeen();
    await waitFor(
      "Pi's heartbeat recovery after the unknown slash completed",
      async () => (await proof.lastSeen()) > completedAtRegistration
    );
    const receipt = await latest(id);
    const thread = await getThread(id);
    requireCondition(
      receipt.write_receipt === "written" && !!receipt.written_at,
      "the completed unknown slash lost its native written receipt"
    );
    requireCondition(
      !receipt.reply_id && thread.replies.length === 0,
      "the completed unknown slash acquired a false interruption reply"
    );
    const native = proof.counts(token);
    requireCondition(
      native.users === 1 && native.cards === 0,
      "the unknown slash prompt did not remain exactly one native user row"
    );
    emit({ kind: "scenario-complete", host, scenario: "slash-prompt", id, ...native, receipt });
  }
  const nativeUsers = () =>
    proof.transcriptFiles().reduce(
      (total, file) =>
        total +
        readFileSync(file, "utf8")
          .split("\n")
          .slice(0, -1)
          .filter((line) => {
            const row = JSON.parse(line);
            return row.type === "message" && row.message?.role === "user";
          }).length,
      0
    );
  const before = nativeUsers();
  const id = await proof.send("/whoami");
  await waitFor("Pi's durable completion of the actual /whoami command", () =>
    proof.transcriptFiles().some((file) =>
      readFileSync(file, "utf8")
        .split("\n")
        .slice(0, -1)
        .some((line) => {
          const row = JSON.parse(line);
          return (
            row.type === "custom" &&
            row.customType === "envoy-dispatch-command-receipt" &&
            row.data?.session_id === proof.session &&
            row.data?.message_id === id &&
            row.data?.state === "succeeded"
          );
        })
    )
  );
  const completedAtRegistration = await proof.lastSeen();
  await waitFor(
    "a real heartbeat after /whoami completed",
    async () => (await proof.lastSeen()) > completedAtRegistration
  );
  await waitFor("the command's settled native consumer", () => proof.drained(proof.session));
  const notice = page
    .locator(`[data-message-id="dispatch:${id}"]`)
    .getByTestId("agent-delivery-notice");
  const delivered = async () =>
    (await notice.filter({ hasText: "Delivered to the session's conversation." }).count()) === 1;
  const unchanged = async () => {
    const receipt = await latest(id);
    const thread = await getThread(id);
    requireCondition(
      nativeUsers() === before && proof.counts(id).users === 0 && proof.counts(id).cards === 0,
      "/whoami fabricated a native user row or card"
    );
    requireCondition(
      !receipt.reply_id && thread.replies.length === 0,
      "/whoami fabricated a reply"
    );
    return receipt;
  };
  await waitFor(
    "the successful silent command's positive receipt",
    async () => (await latest(id)).write_receipt === "written"
  );
  await waitFor("the silent command's delivered live-view notice", delivered);
  emit({
    kind: "silent-command-live",
    host,
    session: proof.session,
    id,
    nativeUserRowsAdded: nativeUsers() - before,
    delivered: await delivered(),
    receipt: await unchanged(),
  });
  await page.screenshot({ path: join(proof.evidence, "screenshots", `pi-${id}-silent-live.png`) });
  await proof.stop("SIGKILL");
  await waitFor("the listener to declare the silent command's host gone", proof.gone);
  await page.reload();
  await page.getByTestId("agent-composer").waitFor();
  await waitFor("the silent command to stay delivered after death", delivered);
  const receipt = await unchanged();
  emit({
    kind: "silent-command-gone",
    host,
    session: proof.session,
    id,
    listenerState: "gone",
    nativeUserRowsAdded: nativeUsers() - before,
    delivered: await delivered(),
    receipt,
  });
  await page.screenshot({ path: join(proof.evidence, "screenshots", `pi-${id}-silent-gone.png`) });
  requireCondition(
    receipt.write_receipt === "written" && !!receipt.written_at && (await delivered()),
    "silent command did not stay delivered after host death"
  );
  emit({ kind: "scenario-complete", host, scenario: "silent-command", id });
}
