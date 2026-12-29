import { verifyGitHubAct } from "../kinds/github/acts.ts";
import { authenticatedAct } from "./act-request.ts";
import { actText, authorizeAct, currentActRevision, transitionAct } from "./act-state.ts";
import type { ActWrite } from "./act-types.ts";
import { loadConfig, type ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import type { Ledger } from "./ledger.ts";

export async function sendGitHubReversal(
  config: ProxyConfig,
  ledger: Ledger,
  source: ProxyEntry,
  records: readonly ProxyEntry[],
  write: ActWrite,
  session: string,
  token: string
): Promise<{ status: string }> {
  if (source.type !== "stale_caught" || source.undo_state !== "pending")
    throw new Error("No recorded GitHub reversal is pending");
  const authorization = await authorizeAct(config, records, source);
  if ("reason" in authorization) return { status: authorization.reason };
  const context = { entry: source, config, records, text: actText(source) };
  const auth = await authenticatedAct(config, "github", token, session);
  const read = (_config: ProxyConfig, _repository: string, path: string) => auth.request(path);
  const expected = await verifyGitHubAct(context, read);
  if (expected.status !== "stale" || JSON.stringify(expected.undo) !== JSON.stringify(write)) {
    return { status: "The source no longer has the recorded stale act to reverse" };
  }
  const fresh = loadConfig(config.path);
  const latest = await ledger.readDays();
  if (fresh.changed_at !== config.changed_at || !currentActRevision(latest, source))
    return { status: "The reversal or its configuration changed before send" };
  const decision = await authorizeAct(fresh, latest, source);
  if ("reason" in decision) return { status: decision.reason };
  await transitionAct(
    ledger,
    source,
    session,
    "stale_caught",
    {
      state: "undo_pending",
      undo_state: "sending",
      undo_write: write,
      undo_token_id: auth.tokenId,
      undo_judge_session: session,
    },
    { ifRunning: true }
  );
  try {
    const response = await auth.request(write.path, write);
    await response.body?.cancel();
  } catch {
    // A timed out write may already have reached the source.
  }
  return { status: "sending" };
}
