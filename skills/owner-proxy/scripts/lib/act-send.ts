import { dispatchActRouteFailure, prepareDispatchAct } from "../kinds/dispatch/acts.ts";
import { prepareGitHubAct } from "../kinds/github/acts.ts";
import { deploymentDependency } from "./act-dependency.ts";
import { finishAct, reportAct } from "./act-finish.ts";
import { brokerCommand, writeCredential, writeGrant } from "./act-grant.ts";
import {
  authenticatedAct,
  credentialEnv,
  decodeActRead,
  dispatchOrigin,
  writeRefusal,
} from "./act-request.ts";
import { sendGitHubReversal } from "./act-reverse.ts";
import {
  type ActResult,
  actResult,
  actText,
  authorizeAct,
  currentAct,
  currentActRevision,
  transitionAct,
} from "./act-state.ts";
import type { ActWrite } from "./act-types.ts";
import { loadConfig, type ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { field, stringField } from "./json.ts";
import { type Ledger, LedgerConflictError, openLedger } from "./ledger.ts";
import { requireCurrentLedger, withLedgerLocationLock } from "./lifecycle-location.ts";

export async function sendIntent(
  config: ProxyConfig,
  entry: ProxyEntry,
  session: string
): Promise<ActResult> {
  const { name } = writeCredential(config, entry);
  const ledger = openLedger(requireCurrentLedger(config));
  const grant = name && writeGrant(config, await ledger.readDays(), name);
  const result =
    name &&
    grant &&
    (await brokerCommand(name, grant, ["send", config.path, name, entry.id, session]));
  if (result && result.code === 0) return JSON.parse(result.stdout);
  const after = await ledger.readDays();
  const latest = after.findLast((row) => row.intent_id === entry.id);
  if (latest && latest.id !== entry.id) return actResult(latest);
  const lostGrant = !name || !grant || (result && result.code === 78);
  if (lostGrant) {
    return actResult(
      await transitionAct(ledger, entry, session, "cancelled", {
        reason: "The broker did not release the write grant",
        state: "final",
        mode: "shadow",
      })
    );
  }
  return cancelBeforeSend(
    config,
    ledger,
    entry,
    session,
    "The act failed before sending. The item needs a new judgement."
  );
}

async function cancelBeforeSend(
  config: ProxyConfig,
  ledger: Ledger,
  entry: ProxyEntry,
  session: string,
  reason: string
) {
  const failure = "pre_send_failure";
  const retry = await transitionAct(ledger, entry, session, "cancelled", {
    reason,
    state: "retry",
    act_failure: failure,
  });
  await reportAct({ config, ledger }, retry, failure, reason);
  return actResult(retry);
}

export async function reverseGitHub(
  config: ProxyConfig,
  source: ProxyEntry,
  write: ActWrite,
  session: string
) {
  const { name } = writeCredential(config, source);
  const grant =
    name && writeGrant(config, await openLedger(requireCurrentLedger(config)).readDays(), name);
  if (!name || !grant) return "The reversal has no live write grant";
  const command = await brokerCommand(name, grant, [
    "reverse",
    config.path,
    name,
    source.id,
    session,
    JSON.stringify(write),
  ]);
  return command.code === 0
    ? stringField(JSON.parse(command.stdout), "status")
    : "The reversal outcome could not be determined";
}

async function runReleased(
  operation: string,
  path: string,
  secret: string,
  id: string,
  session: string,
  token: string,
  reverse?: string
) {
  const config = loadConfig(path);
  const ledger = openLedger(requireCurrentLedger(config));
  const records = await ledger.readDays();
  const previous = records.find((row) => row.id === id);
  if (
    !previous ||
    !(operation === "reverse"
      ? currentActRevision(records, previous)
      : currentAct(records, previous))
  )
    throw new LedgerConflictError("The act was replaced before credential release");
  const { service, name } = writeCredential(config, previous);
  if (name !== secret) throw new Error("The configured write grant changed before send");
  if (operation === "reverse") {
    if (service !== "github" || typeof reverse !== "string")
      throw new Error("Missing GitHub reversal");
    return sendGitHubReversal(
      config,
      ledger,
      previous,
      records,
      JSON.parse(reverse),
      session,
      token
    );
  }
  if (operation !== "send" || previous.type !== "intent" || previous.judge_session !== session)
    throw new Error("Only the original judge can send its pending intent");
  const authorization = await authorizeAct(config, records, previous);
  if ("reason" in authorization)
    return actResult(
      await transitionAct(ledger, previous, session, "cancelled", {
        reason: authorization.reason,
        state: "final",
      })
    );
  const auth = await authenticatedAct(config, service, token, session);
  const get = async (path: string) => decodeActRead(await auth.request(path));
  if (service === "dispatch") {
    const failure = await dispatchActRouteFailure(previous.kind ?? "", dispatchOrigin(), get);
    if (failure) return cancelBeforeSend(config, ledger, previous, session, failure);
  }
  const context = { config, entry: previous, records, text: actText(previous) };
  const prepared =
    service === "github"
      ? await prepareGitHubAct(context, (_, __, path) => auth.request(path))
      : await prepareDispatchAct(context, get);
  if (prepared.status !== "ready") {
    return actResult(
      await transitionAct(ledger, previous, session, "cancelled", {
        reason: prepared.reason,
        state: prepared.linked_item
          ? "waiting_linked_github"
          : prepared.status === "changed"
            ? "retry"
            : prepared.status === "wait" && service === "github"
              ? "waiting_dependency"
              : "final",
        ...(prepared.linked_item && { linked_item: prepared.linked_item }),
      })
    );
  }
  const refreshed = loadConfig(path);
  const latest = await ledger.readDays();
  if (refreshed.changed_at !== config.changed_at || !currentAct(latest, previous))
    return actResult(previous, "changed");
  const decision = await authorizeAct(refreshed, latest, previous);
  if ("reason" in decision)
    return actResult(
      await transitionAct(ledger, previous, session, "cancelled", {
        reason: decision.reason,
        state: "final",
      })
    );
  if (deploymentDependency(previous, latest) !== "ready")
    return actResult(
      await transitionAct(ledger, previous, session, "cancelled", {
        reason: "The exact newer approval changed before the write",
        state: "waiting_dependency",
      })
    );
  const sending = await transitionAct(
    ledger,
    previous,
    session,
    "sending",
    {
      ...(auth.tokenId && { token_id: auth.tokenId }),
      mode_scope: decision.scope,
      ...(service === "dispatch" && { source_event_head: auth.eventHead }),
    },
    { ifRunning: true, ifLatestItem: true }
  );
  let row = sending;
  try {
    const response = await auth.request(prepared.write.path, prepared.write);
    const writeEventIds =
      service === "dispatch" && response.ok
        ? field(field(await response.json().catch(() => null), "write_recipients"), "event_ids")
        : undefined;
    const refusal = response.bodyUsed ? undefined : await writeRefusal(response);
    if (refusal)
      return actResult(
        await transitionAct(ledger, sending, session, "cancelled", {
          reason: refusal,
          state: refusal === "ASK_CLOSED" ? "final" : "retry",
        })
      );
    row = await transitionAct(ledger, sending, session, "sent", {
      http_status: response.status,
      ...(Array.isArray(writeEventIds) && {
        write_event_ids: writeEventIds.filter(
          (id: unknown) => typeof id === "number" && Number.isSafeInteger(id) && id > 0
        ),
      }),
    });
  } catch (error) {
    if (error instanceof LedgerConflictError) throw error;
  }
  return finishAct({
    config,
    ledger,
    entry: row,
    session,
    undo: (write, source) => reverseGitHub(config, source, write, session),
  });
}

if (import.meta.main) {
  const token = process.env[credentialEnv] ?? "";
  delete process.env[credentialEnv];
  try {
    const [operation, path, secret, id, session, reverse] = Bun.argv.slice(2);
    if (!operation || !path || !secret || !id || !session)
      throw new Error("Missing bounded act arguments");
    const result = await withLedgerLocationLock(path, false, () =>
      runReleased(operation, path, secret, id, session, token, reverse)
    );
    console.log(JSON.stringify(result));
  } catch {
    console.log(JSON.stringify({ error: "The one-call act could not complete" }));
    process.exitCode = 1;
  }
}
