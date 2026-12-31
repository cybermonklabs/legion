import { verifyDispatchAct } from "../kinds/dispatch/acts.ts";
import { type ReleasedGrant, recheckGitHubSendAuthority } from "./act-authority.ts";
import { finishAct } from "./act-finish.ts";
import { type AuthenticatedAct, authenticatedAct, decodeActRead } from "./act-request.ts";
import { actResult, actText, authorizeAct, transitionAct } from "./act-state.ts";
import type { ActWrite } from "./act-types.ts";
import { dispatchCreateKey, dispatchRetryWindowOpen } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { field, stringField } from "./json.ts";
import type { Ledger } from "./ledger.ts";

interface DispatchWrite {
  path: string;
  body: string;
  key: string;
}

interface Phase {
  config: ProxyConfig;
  ledger: Ledger;
  entry: ProxyEntry;
  session: string;
}

const changedCodes = new Set([
  "ASK_EDITED",
  "ASK_WAITING_PERSON_CHANGED",
  "REVIEW_VERSION_MOVED",
  "APPROVAL_REQUEST_MOVED",
]);

export function dispatchCheckpoint(entry: ProxyEntry, write: ActWrite): DispatchWrite {
  const intent = stringField(entry, "intent_id");
  if (!intent || write.method !== "POST")
    throw new Error("A Dispatch act needs a keyed intent POST");
  return {
    path: write.path,
    body: JSON.stringify(write.body),
    key: dispatchCreateKey("act", intent),
  };
}

function persistedWrite(entry: ProxyEntry): DispatchWrite | undefined {
  const { dispatch_write: saved } = entry;
  const path = stringField(saved, "path");
  const body = stringField(saved, "body");
  const key = stringField(saved, "key");
  const intent = stringField(entry, "intent_id");
  if (
    !intent ||
    key !== dispatchCreateKey("act", intent) ||
    !body ||
    !/^\/api\/(?:v1\/asks\/[\da-f-]+\/answer|v2\/artifacts\/[\da-f-]+\/approval-request-reviews)$/.test(
      path
    )
  )
    return;
  return { path, body, key };
}

export async function sendDispatchCheckpoint(
  phase: Phase,
  auth: AuthenticatedAct,
  write: DispatchWrite
) {
  const { ledger, entry, session } = phase;
  let response: Response;
  try {
    response = await auth.request(write.path, { method: "POST", body: write.body, key: write.key });
  } catch {
    return finishAct(phase);
  }
  const payload: unknown = await response.json().catch(() => undefined);
  const echo = response.headers.get("idempotency-key") === write.key;
  const code = stringField(payload, "code") || stringField(field(payload, "error"), "code");
  const refused =
    echo &&
    response.status >= 400 &&
    response.status < 500 &&
    ![401, 408, 429].includes(response.status) &&
    code !== "KEY_IN_FLIGHT" &&
    code !== "KEY_COMMITTED";
  if (refused) {
    return actResult(
      await transitionAct(ledger, entry, session, "cancelled", {
        http_status: response.status,
        reason: code || "Dispatch refused the saved request",
        state: changedCodes.has(code) ? "retry" : "final",
      })
    );
  }
  const committedWithoutReceipt =
    (response.status === 409 && code === "KEY_COMMITTED") ||
    (response.ok &&
      response.headers.get("idempotency-replayed") === "?1" &&
      code === "ANSWER_NOT_KEPT");
  const outcome = !echo
    ? "unsettled"
    : committedWithoutReceipt
      ? "committed_no_receipt"
      : response.ok
        ? "receipt"
        : response.status === 409 && code === "KEY_IN_FLIGHT"
          ? "in_flight"
          : "unsettled";
  const ids = field(field(payload, "write_recipients"), "event_ids");
  const sent = await transitionAct(ledger, entry, session, "sent", {
    http_status: response.status,
    dispatch_key_outcome: outcome,
    ...(outcome === "receipt" && Array.isArray(ids) && { write_event_ids: ids }),
  });
  return finishAct({ ...phase, entry: sent });
}

export async function recoverDispatchCheckpoint(
  phase: Phase,
  records: readonly ProxyEntry[],
  grant: ReleasedGrant,
  token: string
) {
  const { config, ledger, entry } = phase;
  const original = records.find((row) => row.id === entry.intent_id && row.type === "intent");
  const judge = stringField(entry, "judge_session");
  const write = persistedWrite(entry);
  if (!original || !judge || judge !== original.judge_session || !write) return finishAct(phase);
  if (["committed_no_receipt", "receipt"].includes(stringField(entry, "dispatch_key_outcome"))) {
    return finishAct(phase);
  }
  if (!dispatchRetryWindowOpen(original.at)) return finishAct(phase);
  try {
    const auth = await authenticatedAct(config, "dispatch", token, judge);
    if (auth.tokenId !== entry.token_id) return finishAct(phase);
    const verification = await verifyDispatchAct(
      { config, entry, records, text: actText(entry) },
      async (path) => decodeActRead(await auth.request(path))
    );
    if (verification.status !== "unknown") return finishAct({ ...phase, verification });
    const authorization = await authorizeAct(config, records, original);
    if ("reason" in authorization) return finishAct({ ...phase, verification });
    await recheckGitHubSendAuthority(ledger, config, original, entry, grant, authorization.scope);
    if (!dispatchRetryWindowOpen(original.at)) return finishAct({ ...phase, verification });
    return sendDispatchCheckpoint(phase, auth, write);
  } catch {
    return finishAct(phase);
  }
}
