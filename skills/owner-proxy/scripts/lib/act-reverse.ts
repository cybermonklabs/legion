import { isDeepStrictEqual } from "node:util";
import { bindReviewDismissal } from "../kinds/github/act-review.ts";
import { refreshGitHubUndo, verifyGitHubAct } from "../kinds/github/acts.ts";
import {
  ActAuthorityChanged,
  type ReleasedGrant,
  recheckGitHubSendAuthority,
  sendingAuthority,
} from "./act-authority.ts";
import { authenticatedAct } from "./act-request.ts";
import { actText, authorizeAct, matchesActWrite, transitionAct } from "./act-state.ts";
import type { ActCheck, ActWrite } from "./act-types.ts";
import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { field } from "./json.ts";
import type { Ledger } from "./ledger.ts";

async function settleReleasedDeployment(
  ledger: Ledger,
  phase: ProxyEntry,
  session: string,
  verification: ActCheck
): Promise<boolean> {
  if (
    verification.status === "unknown" ||
    field(verification.receipt.read_back, "outcome") !== "released"
  )
    return false;
  const later =
    verification.status === "confirmed" &&
    field(verification.receipt.read_back, "supersession") === "replacement_created_after_write";
  await transitionAct(ledger, phase, session, later ? "confirmed" : "stale_caught", {
    ...verification.receipt,
    state: "final",
    reason: verification.reason,
    undo_state: later ? "not_needed" : "unavailable",
  });
  return true;
}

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
  if (
    source.kind === "deployments" &&
    (await settleReleasedDeployment(ledger, source, session, expected))
  )
    return { status: "settled" };
  if (
    expected.status !== "stale" ||
    !expected.undo ||
    !isDeepStrictEqual(source.undo_write, write) ||
    !(source.kind === "deployments"
      ? matchesActWrite(write, expected.undo, "comment")
      : isDeepStrictEqual(expected.undo, write))
  ) {
    return { status: "The source no longer has the recorded stale act to reverse" };
  }
  const request =
    source.kind === "code_owner_reviews"
      ? bindReviewDismissal(write, source, session, auth.tokenId)
      : expected.undo;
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
        undo_write: request,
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
  let refusal: string | undefined;
  if (
    !(await refreshGitHubUndo({ ...context, entry: sending }, request, read).catch(() => false))
  ) {
    if (source.kind === "deployments") {
      const observed = await verifyGitHubAct({ ...context, entry: sending }, read);
      if (await settleReleasedDeployment(ledger, sending, session, observed))
        return { status: "settled" };
    }
    refusal = "GitHub did not confirm the stale act was still safe to reverse.";
  }
  if (
    !refusal &&
    source.kind === "deployments" &&
    !(await refreshGitHubUndo({ ...context, entry: sending }, request, read).catch(() => false))
  ) {
    refusal = "The last source read did not confirm the replacement approval and pending gate.";
  }
  if (!refusal) {
    try {
      await recheckGitHubSendAuthority(ledger, config, source, sending, grant, authorization.scope);
    } catch (error) {
      refusal =
        error instanceof ActAuthorityChanged
          ? error.message
          : "The act's authority could not be confirmed before reversing.";
    }
  }
  if (refusal) {
    await transitionAct(ledger, sending, session, "stale_caught", {
      state: "final",
      undo_state: "not_sent",
      undo_reason: refusal,
    });
    return { status: refusal };
  }
  try {
    const response = await auth.request(request.path, request);
    await response.body?.cancel().catch(() => undefined);
    await transitionAct(ledger, sending, session, "stale_caught", {
      state: "undo_pending",
      undo_state: "sending",
      undo_http_status: response.status,
    });
  } catch {
    // A timed out write may already have reached the source.
  }
  return { status: "sending" };
}
