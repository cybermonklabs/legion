import { refreshGitHubUndo, verifyGitHubAct } from "../kinds/github/acts.ts";
import { ActAuthorityChanged, type ReleasedGrant, sendingAuthority } from "./act-authority.ts";
import { authenticatedAct } from "./act-request.ts";
import { actText, authorizeAct, transitionAct } from "./act-state.ts";
import type { ActWrite } from "./act-types.ts";
import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import type { Ledger } from "./ledger.ts";

export async function sendGitHubReversal(
  config: ProxyConfig,
  ledger: Ledger,
  source: ProxyEntry,
  records: readonly ProxyEntry[],
  write: ActWrite,
  session: string,
  token: string,
  grant: ReleasedGrant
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
  let sending: ProxyEntry;
  try {
    sending = await transitionAct(
      ledger,
      source,
      session,
      "stale_caught",
      {
        state: "undo_pending",
        undo_state: "sending",
        undo_write: write,
        undo_token_id: auth.tokenId,
        undo_grant_id: grant.id,
        undo_judge_session: session,
      },
      {
        ifRunning: true,
        validateSnapshot: sendingAuthority(config, source, grant, authorization.scope),
      }
    );
  } catch (error) {
    if (!(error instanceof ActAuthorityChanged)) throw error;
    return { status: error.message };
  }
  if (!(await refreshGitHubUndo({ ...context, entry: sending }, write, read).catch(() => false))) {
    const reason = "GitHub did not confirm the stale act was still safe to reverse.";
    await transitionAct(ledger, sending, session, "stale_caught", {
      state: "final",
      undo_state: "not_sent",
      undo_reason: reason,
    });
    return { status: reason };
  }
  try {
    const response = await auth.request(write.path, write);
    await response.body?.cancel();
  } catch {
    // A timed out write may already have reached the source.
  }
  return { status: "sending" };
}
