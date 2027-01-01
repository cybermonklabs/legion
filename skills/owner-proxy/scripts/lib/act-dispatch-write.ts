import { verifyDispatchAct } from "../kinds/dispatch/acts.ts";
import { type ReleasedGrant, recheckGitHubSendAuthority } from "./act-authority.ts";
import { finishAct } from "./act-finish.ts";
import {
  type AuthenticatedAct,
  authenticatedAct,
  decodeDispatchActRead,
  dispatchActJson,
  dispatchRetryWindowOpen,
} from "./act-request.ts";
import { actResult, actText, authorizeAct, transitionAct } from "./act-state.ts";
import type { ActWrite } from "./act-types.ts";
import { dispatchCreateKey } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject, field, stringField } from "./json.ts";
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

function dispatchRead(auth: AuthenticatedAct) {
  return async (path: string) => decodeDispatchActRead(path, await auth.request(path));
}

export async function sendDispatchCheckpoint(
  phase: Phase,
  auth: AuthenticatedAct,
  write: DispatchWrite
) {
  const { ledger, entry, session } = phase;
  const finish = { ...phase, readDispatch: dispatchRead(auth) };
  let response: Response;
  try {
    response = await auth.request(write.path, { method: "POST", body: write.body, key: write.key });
  } catch {
    return finishAct(finish);
  }
  const payload = asObject(await dispatchActJson(response).catch(() => undefined));
  const echo = response.headers.get("idempotency-key") === write.key;
  const code = stringField(payload, "code").trim();
  const typed = typeof payload?.error === "string" && code !== "";
  const success = response.status === (write.path.startsWith("/api/v2/") ? 201 : 200);
  const keyed = echo && typed && response.status === 409;
  const committedWithoutReceipt =
    (keyed && code === "KEY_COMMITTED") ||
    (echo &&
      success &&
      response.headers.get("idempotency-replayed")?.trim() === "?1" &&
      code === "ANSWER_NOT_KEPT");
  const inFlight = keyed && code === "KEY_IN_FLIGHT";
  const refused =
    echo &&
    typed &&
    code !== "KEY_COMMITTED" &&
    code !== "KEY_IN_FLIGHT" &&
    code !== "ANSWER_NOT_KEPT" &&
    ((response.status >= 400 &&
      response.status < 500 &&
      ![401, 408, 429].includes(response.status)) ||
      (response.status === 503 && code === "TRANSACTION_TIMEOUT"));
  if (refused) {
    return actResult(
      await transitionAct(ledger, entry, session, "cancelled", {
        http_status: response.status,
        reason: code,
        state: changedCodes.has(code) ? "retry" : "final",
      })
    );
  }
  let outcome = "unsettled";
  if (committedWithoutReceipt) outcome = "committed_no_receipt";
  else if (inFlight) outcome = "in_flight";
  else if (echo && success && payload && !code) outcome = "receipt";
  const ids = field(field(payload, "write_recipients"), "event_ids");
  const sent = await transitionAct(ledger, entry, session, "sent", {
    http_status: response.status,
    dispatch_key_outcome: outcome,
    ...(outcome === "receipt" && ids !== undefined && { write_event_ids: ids }),
  });
  return finishAct({
    ...(outcome === "receipt" || outcome === "committed_no_receipt" ? phase : finish),
    entry: sent,
  });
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
  let auth: AuthenticatedAct;
  try {
    auth = await authenticatedAct(config, "dispatch", token, judge);
  } catch {
    return finishAct(phase);
  }
  if (auth.tokenId !== entry.token_id) return finishAct(phase);
  const verification = await verifyDispatchAct(
    { config, entry, records, text: actText(entry) },
    dispatchRead(auth)
  ).catch(() => ({ status: "unknown", reason: "The source could not be read back" }) as const);
  const finish = { ...phase, verification };
  if (verification.status !== "missing") return finishAct(finish);
  try {
    const authorization = await authorizeAct(config, records, original);
    if ("reason" in authorization) return finishAct(finish);
    await recheckGitHubSendAuthority(ledger, config, original, entry, grant, authorization.scope);
    if (!dispatchRetryWindowOpen(original.at)) return finishAct(finish);
  } catch {
    return finishAct(finish);
  }
  return sendDispatchCheckpoint(phase, auth, write);
}
